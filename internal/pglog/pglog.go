// Package pglog reads PostgreSQL statement logs in jsonlog and csvlog format.
package pglog

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Phase is the part of the statement a log line describes.
type Phase uint8

const (
	Run    Phase = iota // the statement ran
	Setup               // parse or bind: cost only
	Failed              // the statement raised an error
	End                 // the session closed
)

// Entry is one statement event. T is when the event was logged, which is when
// the statement finished, in Unix microseconds.
type Entry struct {
	T       int64
	Dur     int64 // microseconds
	Session string
	PID     int
	User    string
	DB      string
	App     string
	Phase   Phase
	SQL     string
	Detail  string
	Prep    string // for SQL-level EXECUTE: the PREPARE statement
	HasDur  bool
}

// Stats describes how a log was read.
type Stats struct {
	Lines, Entries, BadLines int
	NoDuration               int
}

type raw struct {
	Timestamp    string `json:"timestamp"`
	User         string `json:"user"`
	DB           string `json:"dbname"`
	PID          int    `json:"pid"`
	SessionID    string `json:"session_id"`
	SessionStart string `json:"session_start"`
	Severity     string `json:"error_severity"`
	Message      string `json:"message"`
	Detail       string `json:"detail"`
	App          string `json:"application_name"`
	Backend      string `json:"backend_type"`
}

var messageRE = regexp.MustCompile(`(?s)^(?:duration: ([0-9.]+) ms)?(?:  )?(?:(statement|parse|bind|execute fetch from|execute) ?([^:]*): (.*))?$`)

// Reader collects entries from one or more files.
type Reader struct {
	Entries []Entry
	Stats   Stats
	offset  map[string]int64 // session -> log time zone offset
	pending map[string]int   // session -> entry still waiting for its duration line
	setup   map[string]int64
}

// NewReader returns an empty Reader.
func NewReader() *Reader {
	return &Reader{offset: map[string]int64{}, pending: map[string]int{}, setup: map[string]int64{}}
}

// ReadFiles reads the named files; "-" is standard input.
func ReadFiles(names []string) (*Reader, error) {
	r := NewReader()
	for _, n := range names {
		if err := r.file(n); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
	}
	r.Finish()
	if len(r.Entries) == 0 {
		return nil, errors.New("no statements found; the log needs log_min_duration_statement = 0 and log_destination = 'jsonlog' or 'csvlog' (run `stale-reads check` against the database)")
	}
	return r, nil
}

func (r *Reader) file(name string) error {
	var in io.Reader = os.Stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	br := bufio.NewReaderSize(in, 1<<20)
	if head, _ := br.Peek(2); bytes.Equal(head, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return err
		}
		defer gz.Close()
		br = bufio.NewReaderSize(gz, 1<<20)
	}
	return r.Read(br)
}

// Read adds the entries of one log.
func (r *Reader) Read(br *bufio.Reader) error {
	head, err := br.Peek(1)
	if err == io.EOF {
		return nil
	} else if err != nil {
		return err
	}
	if head[0] == '{' {
		return r.json(br)
	}
	return r.csv(br)
}

func (r *Reader) json(br *bufio.Reader) error {
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			r.Stats.Lines++
			var e raw
			if json.Unmarshal(line, &e) != nil {
				r.Stats.BadLines++ // the last line of a live log is often cut short
			} else {
				r.add(&e)
			}
		}
		if err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

func (r *Reader) csv(br *bufio.Reader) error {
	c := csv.NewReader(br)
	c.FieldsPerRecord = -1
	c.ReuseRecord = true
	for {
		f, err := c.Read()
		if err == io.EOF {
			return nil
		}
		r.Stats.Lines++
		var pe *csv.ParseError
		if errors.As(err, &pe) {
			r.Stats.BadLines++
			continue
		} else if err != nil {
			return err
		}
		if len(f) < 23 {
			r.Stats.BadLines++
			if r.Stats.Lines == 1 {
				return errors.New("this is neither jsonlog nor csvlog; plain stderr logs are not supported")
			}
			continue
		}
		e := raw{Timestamp: f[0], User: f[1], DB: f[2], SessionID: f[5], SessionStart: f[8],
			Severity: f[11], Message: f[13], Detail: f[14], App: f[22]}
		e.PID, _ = strconv.Atoi(f[3])
		if len(f) > 23 {
			e.Backend = f[23]
		}
		r.add(&e)
	}
}

func parseLocal(s string) (int64, error) {
	if len(s) < 19 {
		return 0, errors.New("short timestamp")
	}
	i := strings.LastIndexByte(s, ' ')
	if i < 11 {
		i = len(s)
	}
	t, err := time.Parse("2006-01-02 15:04:05.999999", s[:i])
	return t.UnixMicro(), err
}

// time converts a log timestamp to Unix time. The zone abbreviation in the log
// is ambiguous (IST is India, Israel and Ireland), so the offset comes from the
// session id instead, which starts with the session's start in Unix time.
func (r *Reader) time(e *raw) (int64, error) {
	t, err := parseLocal(e.Timestamp)
	if err != nil {
		return 0, err
	}
	off, ok := r.offset[e.SessionID]
	if !ok {
		start, err := parseLocal(e.SessionStart)
		hex, _, _ := strings.Cut(e.SessionID, ".")
		unix, err2 := strconv.ParseInt(hex, 16, 64)
		if err != nil || err2 != nil {
			return 0, errors.New("no usable session start")
		}
		off = start - unix*1e6
		r.offset[e.SessionID] = off
	}
	return t - off, nil
}

func (r *Reader) add(e *raw) {
	if e.Backend != "" && e.Backend != "client backend" {
		return
	}
	isErr := e.Severity == "ERROR" || e.Severity == "FATAL"
	if !isErr && e.Severity != "LOG" {
		return
	}
	var m []string
	ended := strings.HasPrefix(e.Message, "disconnection:")
	if !isErr && !ended {
		if m = messageRE.FindStringSubmatch(e.Message); m == nil || m[1] == "" && m[2] == "" {
			return
		}
	}
	t, err := r.time(e)
	if err != nil {
		r.Stats.BadLines++
		return
	}
	out := Entry{T: t, Session: e.SessionID, PID: e.PID, User: e.User, DB: e.DB, App: e.App}
	if isErr || ended {
		delete(r.pending, e.SessionID)
		out.Phase = Failed
		if ended || e.Severity == "FATAL" {
			out.Phase = End
		}
		r.Entries = append(r.Entries, out)
		return
	}
	if m[1] != "" {
		ms, _ := strconv.ParseFloat(m[1], 64)
		out.Dur, out.HasDur = int64(ms*1000+0.5), true
	}
	if m[2] == "" { // a bare duration line belongs to the statement line before it
		if i, ok := r.pending[e.SessionID]; ok {
			r.Entries[i].T, r.Entries[i].Dur, r.Entries[i].HasDur = out.T, out.Dur, true
			delete(r.pending, e.SessionID)
		}
		return
	}
	out.SQL, out.Detail = m[4], e.Detail
	switch m[2] {
	case "parse", "bind", "execute fetch from":
		out.Phase, out.SQL, out.Detail = Setup, "", ""
	}
	if p, ok := strings.CutPrefix(out.Detail, "prepare: "); ok {
		out.Prep, out.Detail = p, ""
	}
	r.Entries = append(r.Entries, out)
	if !out.HasDur && out.Phase == Run {
		r.pending[e.SessionID] = len(r.Entries) - 1
	}
}

// Finish puts the entries in time order.
func (r *Reader) Finish() {
	r.Stats.Entries = len(r.Entries)
	for i := range r.Entries {
		if r.Entries[i].Phase == Run && !r.Entries[i].HasDur {
			r.Stats.NoDuration++
		}
	}
	sort.SliceStable(r.Entries, func(i, j int) bool { return r.Entries[i].T < r.Entries[j].T })
}

// Null stands for a NULL parameter.
const Null = "\x00null"

// Params parses "Parameters: $1 = 'x', $2 = NULL". A missing key means the value
// was cut short by log_parameter_max_length.
func Params(detail string) map[int]string {
	i := strings.Index(detail, "$")
	if i < 0 || !strings.HasPrefix(strings.ToLower(detail), "parameters:") {
		return nil
	}
	out := map[int]string{}
	s := detail[i:]
	for strings.HasPrefix(s, "$") {
		eq := strings.Index(s, " = ")
		if eq < 0 {
			break
		}
		n, err := strconv.Atoi(s[1:eq])
		if err != nil {
			break
		}
		s = s[eq+3:]
		if !strings.HasPrefix(s, "'") {
			out[n] = Null
			if c := strings.Index(s, ", "); c >= 0 {
				s = s[c+2:]
				continue
			}
			break
		}
		var b strings.Builder
		j := 1
		for j < len(s) {
			if s[j] == '\'' {
				if j+1 < len(s) && s[j+1] == '\'' {
					b.WriteByte('\'')
					j += 2
					continue
				}
				break
			}
			b.WriteByte(s[j])
			j++
		}
		if v := b.String(); !strings.HasSuffix(v, "...") {
			out[n] = v
		}
		if j >= len(s) {
			break
		}
		s = strings.TrimPrefix(s[j+1:], ", ")
	}
	return out
}
