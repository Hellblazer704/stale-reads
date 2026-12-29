// Package proxy finds out what really happens: it sits in front of a primary,
// runs every movable read on a replica as well, and records whether the two
// answers differ. It knows nothing about the lag model or the conflict rules.
package proxy

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hellblazer704/stale-reads/internal/sqlscan"
)

// Observation is the outcome of one read that ran on both servers.
type Observation struct {
	T       int64 // Unix microseconds, when both copies were sent
	PID     int   // primary backend
	Seq     int   // position among the session's successful statements
	Differs bool
	Failed  bool // the replica refused or cancelled it
}

// Config describes a proxy.
type Config struct {
	Listen  string
	Primary string // host:port or socket path of the primary
	Replica string // connection string of the replica
	Options sqlscan.Options
	Observe func(Observation)
	Log     *slog.Logger
}

// Proxy is a running proxy.
type Proxy struct {
	cfg      Config
	ln       net.Listener
	mu       sync.Mutex
	parsed   map[string]verdict
	Compared atomic.Int64
	Differed atomic.Int64
	Errors   atomic.Int64
	Skipped  atomic.Int64 // reads in pipelines, which are passed on unchecked
}

type verdict struct{ mirror, writes, set bool }

// Start listens and serves until ctx ends.
func Start(ctx context.Context, cfg Config) (*Proxy, error) {
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, err
	}
	p := &Proxy{cfg: cfg, ln: ln, parsed: map[string]verdict{}}
	go func() { <-ctx.Done(); ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				if err := p.serve(ctx, c); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
					cfg.Log.Debug("session ended", "err", err)
				}
			}()
		}
	}()
	return p, nil
}

// Addr is the listening address.
func (p *Proxy) Addr() net.Addr { return p.ln.Addr() }

func (p *Proxy) judge(sql string) verdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := p.parsed[sql]; ok {
		return v
	}
	var v verdict
	stmts, err := sqlscan.Analyze(sql, p.cfg.Options)
	if err == nil {
		v.mirror = len(stmts) == 1 && stmts[0].Kind == sqlscan.Read && stmts[0].Pinned == "" && !stmts[0].Unstable
		for _, s := range stmts {
			v.writes = v.writes || s.Kind == sqlscan.Write || s.Kind == sqlscan.Opaque || s.Pinned != ""
		}
		up := strings.ToUpper(strings.TrimSpace(sql))
		v.set = len(stmts) == 1 && strings.HasPrefix(up, "SET ") && !strings.HasPrefix(up, "SET LOCAL") && !strings.HasPrefix(up, "SET TRANSACTION")
	} else {
		v.writes = true
	}
	if len(p.parsed) < 100_000 {
		p.parsed[sql] = v
	}
	return v
}

type message struct {
	typ  byte
	body []byte
}

func readMessage(r *bufio.Reader) (message, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return message{}, err
	}
	n := int(binary.BigEndian.Uint32(h[1:])) - 4
	if n < 0 || n > 1<<30 {
		return message{}, fmt.Errorf("bad message length %d", n)
	}
	m := message{h[0], make([]byte, n)}
	_, err := io.ReadFull(r, m.body)
	return m, err
}

func (m message) write(w *bufio.Writer) error {
	var h [5]byte
	h[0] = m.typ
	binary.BigEndian.PutUint32(h[1:], uint32(len(m.body)+4))
	w.Write(h[:])
	_, err := w.Write(m.body)
	return err
}

type prepared struct {
	sql  string
	oids []uint32
}

type portal struct {
	stmt           prepared
	params         [][]byte
	formats, wants []int16
}

// batch is what the client sent up to one Sync or Query.
type batch struct {
	simple   bool
	executes int
	sum      uint64 // of the primary's rows
	rows     int
	failed   bool
	mirror   chan answer // nil when not mirrored
	sent     int64
}

type answer struct {
	sum  uint64
	rows int
	err  error
}

type session struct {
	p       *Proxy
	replica *pgconn.PgConn
	startup map[string]string
	pid     int
	seq     int
	mu      sync.Mutex
	queue   []*batch
	status  byte
	wrote   bool // the open transaction may have written
}

func dial(addr string) (net.Conn, error) {
	if strings.HasPrefix(addr, "/") {
		return net.Dial("unix", addr)
	}
	return net.Dial("tcp", addr)
}

func (p *Proxy) serve(ctx context.Context, client net.Conn) error {
	defer client.Close()
	cr := bufio.NewReader(client)
	var first []byte
	for {
		var h [4]byte
		if _, err := io.ReadFull(cr, h[:]); err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint32(h[:]))
		if n < 8 || n > 1<<20 {
			return fmt.Errorf("bad startup length %d", n)
		}
		body := make([]byte, n-4)
		if _, err := io.ReadFull(cr, body); err != nil {
			return err
		}
		code := binary.BigEndian.Uint32(body)
		if code == 80877103 || code == 80877104 { // TLS or GSS encryption: not offered
			if _, err := client.Write([]byte{'N'}); err != nil {
				return err
			}
			continue
		}
		first = append(h[:], body...)
		if code == 80877102 { // cancel request
			up, err := dial(p.cfg.Primary)
			if err != nil {
				return err
			}
			defer up.Close()
			_, err = up.Write(first)
			return err
		}
		break
	}
	up, err := dial(p.cfg.Primary)
	if err != nil {
		return err
	}
	defer up.Close()
	if _, err := up.Write(first); err != nil {
		return err
	}
	s := &session{p: p, startup: map[string]string{}, status: 0}
	fields := strings.Split(string(first[8:]), "\x00")
	for i := 0; i+1 < len(fields) && fields[i] != ""; i += 2 {
		s.startup[fields[i]] = fields[i+1]
	}
	stop := context.AfterFunc(ctx, func() { client.Close(); up.Close() })
	defer stop()
	done := make(chan error, 1)
	go func() {
		err := s.fromServer(bufio.NewReader(up), bufio.NewWriter(client))
		client.Close()
		up.Close()
		done <- err
	}()
	err = s.fromClient(ctx, cr, bufio.NewWriter(up))
	up.Close()
	<-done
	if s.replica != nil {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		s.replica.Close(c)
		cancel()
	}
	return err
}

func cstr(b []byte) (string, []byte) {
	for i, c := range b {
		if c == 0 {
			return string(b[:i]), b[i+1:]
		}
	}
	return string(b), nil
}

func be16(b []byte) (int, []byte) {
	if len(b) < 2 {
		return 0, nil
	}
	return int(int16(binary.BigEndian.Uint16(b))), b[2:]
}

func shorts(b []byte) ([]int16, []byte) {
	n, b := be16(b)
	out := make([]int16, 0, max(n, 0))
	for ; n > 0; n-- {
		var v int
		v, b = be16(b)
		out = append(out, int16(v))
	}
	return out, b
}

func (s *session) fromClient(ctx context.Context, r *bufio.Reader, w *bufio.Writer) error {
	stmts := map[string]prepared{}
	portals := map[string]portal{}
	var runs []portal // Execute messages since the last Sync
	for {
		m, err := readMessage(r)
		if err != nil {
			return err
		}
		switch m.typ {
		case 'P':
			name, b := cstr(m.body)
			sql, b := cstr(b)
			n, b := be16(b)
			st := prepared{sql: sql}
			for ; n > 0 && len(b) >= 4; n-- {
				st.oids = append(st.oids, binary.BigEndian.Uint32(b))
				b = b[4:]
			}
			stmts[name] = st
		case 'B':
			name, b := cstr(m.body)
			from, b := cstr(b)
			pt := portal{stmt: stmts[from]}
			pt.formats, b = shorts(b)
			n, b := be16(b)
			for ; n > 0 && len(b) >= 4; n-- {
				l := int(int32(binary.BigEndian.Uint32(b)))
				b = b[4:]
				if l < 0 || l > len(b) {
					pt.params = append(pt.params, nil)
					continue
				}
				pt.params = append(pt.params, b[:l:l])
				b = b[l:]
			}
			pt.wants, _ = shorts(b)
			portals[name] = pt
		case 'E':
			name, _ := cstr(m.body)
			runs = append(runs, portals[name])
		case 'S':
			s.flushPoint(ctx, &batch{executes: len(runs)}, runs)
			runs = nil
		case 'Q':
			sql, _ := cstr(m.body)
			s.flushPoint(ctx, &batch{simple: true, executes: 1}, []portal{{stmt: prepared{sql: sql}}})
		}
		if err := m.write(w); err != nil {
			return err
		}
		if r.Buffered() == 0 || m.typ == 'S' || m.typ == 'Q' {
			if err := w.Flush(); err != nil {
				return err
			}
		}
		if m.typ == 'X' {
			return nil
		}
	}
}

// flushPoint queues a batch and, if it is one movable read, sends the same read
// to the replica at the same moment.
func (s *session) flushPoint(ctx context.Context, b *batch, runs []portal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idle := len(s.queue) == 0
	s.queue = append(s.queue, b)
	if len(runs) == 0 {
		return
	}
	var v verdict
	for _, r := range runs {
		x := s.p.judge(r.stmt.sql)
		v.writes = v.writes || x.writes
		v.mirror, v.set = x.mirror, x.set
	}
	if v.writes {
		s.wrote = true
	}
	if len(runs) > 1 || !idle {
		if v.mirror {
			s.p.Skipped.Add(1)
		}
		return
	}
	if v.set && s.replica != nil || v.set && s.connect(ctx) == nil {
		s.replica.Exec(ctx, runs[0].stmt.sql).Close()
		return
	}
	if !v.mirror || s.wrote && s.status != 'I' || s.status == 'E' {
		return
	}
	if s.replica == nil || s.replica.IsClosed() {
		if err := s.connect(ctx); err != nil {
			s.p.cfg.Log.Warn("replica connection failed", "err", err)
			s.p.Errors.Add(1)
			return
		}
	}
	b.mirror, b.sent = make(chan answer, 1), time.Now().UnixMicro()
	go func(run portal) { b.mirror <- ask(ctx, s.replica, run, b.simple) }(runs[0])
}

func (s *session) connect(ctx context.Context) error {
	cfg, err := pgconn.ParseConfig(s.p.cfg.Replica)
	if err != nil {
		return err
	}
	for k, v := range s.startup {
		switch k {
		case "user", "replication":
		case "database":
			cfg.Database = v
		default:
			cfg.RuntimeParams[k] = v
		}
	}
	s.replica, err = pgconn.ConnectConfig(ctx, cfg)
	return err
}

func rowSum(row [][]byte) uint64 {
	h := fnv.New64a()
	var n [4]byte
	for _, f := range row {
		l := len(f)
		if f == nil {
			l = -1
		}
		binary.BigEndian.PutUint32(n[:], uint32(int32(l)))
		h.Write(n[:])
		h.Write(f)
	}
	return h.Sum64()
}

func ask(ctx context.Context, c *pgconn.PgConn, run portal, simple bool) (a answer) {
	read := func(rr *pgconn.ResultReader) {
		for rr.NextRow() {
			a.sum += rowSum(rr.Values())
			a.rows++
		}
	}
	if simple {
		mr := c.Exec(ctx, run.stmt.sql)
		for mr.NextResult() {
			read(mr.ResultReader())
		}
		a.err = mr.Close()
		return a
	}
	rr := c.ExecParams(ctx, run.stmt.sql, run.params, run.stmt.oids, run.formats, run.wants)
	read(rr)
	_, a.err = rr.Close()
	return a
}

func dataRow(b []byte) [][]byte {
	n, b := be16(b)
	row := make([][]byte, 0, max(n, 0))
	for ; n > 0 && len(b) >= 4; n-- {
		l := int(int32(binary.BigEndian.Uint32(b)))
		b = b[4:]
		if l < 0 {
			row = append(row, nil)
			continue
		}
		if l > len(b) {
			break
		}
		row = append(row, b[:l:l])
		b = b[l:]
	}
	return row
}

func (s *session) fromServer(r *bufio.Reader, w *bufio.Writer) error {
	for {
		m, err := readMessage(r)
		if err != nil {
			return err
		}
		s.mu.Lock()
		var b *batch
		if len(s.queue) > 0 {
			b = s.queue[0]
		}
		s.mu.Unlock()
		switch m.typ {
		case 'K':
			if len(m.body) >= 4 {
				s.pid = int(binary.BigEndian.Uint32(m.body))
			}
		case 'D':
			if b != nil && b.mirror != nil {
				b.sum += rowSum(dataRow(m.body))
				b.rows++
			}
		case 'C', 'I', 's':
			if b != nil && !b.simple {
				s.seq++
			}
		case 'E':
			if b != nil {
				b.failed = true
			}
		case 'Z':
			if b != nil && b.simple && !b.failed {
				s.seq++
			}
			s.settle(b)
			s.mu.Lock()
			if b != nil {
				s.queue = s.queue[1:]
			}
			if len(m.body) == 1 {
				s.status = m.body[0]
			}
			if s.status == 'I' {
				s.wrote = false
			}
			s.mu.Unlock()
		}
		if err := m.write(w); err != nil {
			return err
		}
		if r.Buffered() == 0 {
			if err := w.Flush(); err != nil {
				return err
			}
		}
	}
}

// settle compares the two answers before the client may send its next statement.
func (s *session) settle(b *batch) {
	if b == nil || b.mirror == nil {
		return
	}
	a := <-b.mirror
	if b.failed {
		return
	}
	o := Observation{T: b.sent, PID: s.pid, Seq: s.seq, Failed: a.err != nil}
	if a.err != nil {
		s.p.Errors.Add(1)
		s.p.cfg.Log.Debug("replica error", "err", a.err)
	} else {
		o.Differs = a.sum != b.sum || a.rows != b.rows
		s.p.Compared.Add(1)
		if o.Differs {
			s.p.Differed.Add(1)
		}
	}
	s.p.cfg.Observe(o)
}

// WriteCSV saves observations.
func WriteCSV(w io.Writer, obs []Observation) error {
	b := bufio.NewWriter(w)
	fmt.Fprintln(b, "unix_micros,pid,seq,differs,failed")
	for _, o := range obs {
		fmt.Fprintf(b, "%d,%d,%d,%t,%t\n", o.T, o.PID, o.Seq, o.Differs, o.Failed)
	}
	return b.Flush()
}

// ReadCSV loads observations.
func ReadCSV(path string) ([]Observation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, err
	}
	var out []Observation
	for i, r := range rows {
		if i == 0 {
			continue
		}
		if len(r) != 5 {
			return nil, fmt.Errorf("%s: line %d has %d fields, want 5", path, i+1, len(r))
		}
		var o Observation
		o.T, _ = strconv.ParseInt(r[0], 10, 64)
		o.PID, _ = strconv.Atoi(r[1])
		o.Seq, _ = strconv.Atoi(r[2])
		o.Differs, o.Failed = r[3] == "true", r[4] == "true"
		out = append(out, o)
	}
	return out, nil
}
