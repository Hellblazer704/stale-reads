package pglog

import (
	"bufio"
	"reflect"
	"strings"
	"testing"
)

const jsonLog = `{"timestamp":"2026-12-29 23:40:08.892 IST","user":"u","dbname":"d","pid":7,"session_id":"6b33f780.1ac8","session_start":"2026-12-29 23:40:08 IST","error_severity":"LOG","message":"duration: 0.129 ms  statement: commit;","application_name":"web","backend_type":"client backend"}
{"timestamp":"2026-12-29 23:40:08.893 IST","user":"u","dbname":"d","pid":7,"session_id":"6b33f780.1ac8","session_start":"2026-12-29 23:40:08 IST","error_severity":"LOG","message":"duration: 0.047 ms  bind s1/p1: select 'a: b' where id=$1","detail":"parameters: $1 = '1'","backend_type":"client backend"}
{"timestamp":"2026-12-29 23:40:08.894 IST","user":"u","dbname":"d","pid":7,"session_id":"6b33f780.1ac8","session_start":"2026-12-29 23:40:08 IST","error_severity":"LOG","message":"duration: 0.010 ms  execute s1/p1: select 'a: b' where id=$1","detail":"parameters: $1 = '1'","backend_type":"client backend"}
{"timestamp":"2026-12-29 23:40:08.894 IST","pid":9,"session_id":"6b33f780.1ac8","session_start":"2026-12-29 23:40:08 IST","error_severity":"LOG","message":"checkpoint starting: time","backend_type":"checkpointer"}
{"timestamp":"2026-12-29 23:40:08.895 IST","user":"u","dbname":"d","pid":7,"session_id":"6b33f780.1ac8","session_start":"2026-12-29 23:40:08 IST","error_severity":"ERROR","message":"division by zero","statement":"select 1/0","backend_type":"client backend"}
{"timestamp":"2026-12-29 23:4`

const csvLog = `2026-12-29 23:40:08.920 IST,"u","d",6859,"[local]",6b33f780.1acb,3,"SELECT",2026-12-29 23:40:08 IST,3/13,0,LOG,00000,"duration: 0.014 ms  execute P_0: select ""x"",
  1 from a where id=$1;","parameters: $1 = '2'",,,,,,,,"pgbench","client backend",,0
`

func read(t *testing.T, s string) *Reader {
	t.Helper()
	r := NewReader()
	if err := r.Read(bufio.NewReader(strings.NewReader(s))); err != nil {
		t.Fatal(err)
	}
	r.Finish()
	return r
}

func TestJSON(t *testing.T) {
	r := read(t, jsonLog)
	if len(r.Entries) != 4 || r.Stats.BadLines != 1 {
		t.Fatalf("%d entries, %d bad", len(r.Entries), r.Stats.BadLines)
	}
	// 0x6b33f780 is 2026-12-29 18:10:08 UTC, whatever "IST" means.
	if e := r.Entries[0]; e.T != 0x6b33f780*1_000_000+892_000 || e.Dur != 129 || e.SQL != "commit;" || e.App != "web" {
		t.Errorf("%+v", e)
	}
	if e := r.Entries[1]; e.Phase != Setup || e.Dur != 47 {
		t.Errorf("%+v", e)
	}
	if e := r.Entries[2]; e.Phase != Run || e.SQL != "select 'a: b' where id=$1" || e.Detail != "parameters: $1 = '1'" {
		t.Errorf("%+v", e)
	}
	if r.Entries[3].Phase != Failed {
		t.Error("error line missed")
	}
}

func TestCSV(t *testing.T) {
	r := read(t, csvLog)
	if len(r.Entries) != 1 || r.Entries[0].SQL != "select \"x\",\n  1 from a where id=$1;" || r.Entries[0].App != "pgbench" {
		t.Fatalf("%+v", r.Entries)
	}
}

func TestSeparateDurationLines(t *testing.T) { // log_statement=all with log_duration=on
	line := func(ms, msg string) string {
		return `{"timestamp":"2026-12-29 23:40:08.` + ms + ` IST","pid":7,"session_id":"6b33f780.1","session_start":"2026-12-29 23:40:08 IST","error_severity":"LOG","message":"` + msg + `","backend_type":"client backend"}` + "\n"
	}
	r := read(t, line("100", "statement: select 1")+line("150", "duration: 50.000 ms")+line("160", "statement: select 2"))
	if len(r.Entries) != 2 || r.Entries[0].Dur != 50000 || r.Entries[0].T%1000000 != 150000 || r.Stats.NoDuration != 1 {
		t.Fatalf("%+v %+v", r.Entries, r.Stats)
	}
}

func TestStderrRefused(t *testing.T) {
	if err := NewReader().Read(bufio.NewReader(strings.NewReader("2026-12-29 LOG:  duration: 1 ms\n"))); err == nil {
		t.Error("a stderr log was accepted")
	}
}

func TestParams(t *testing.T) {
	got := Params("Parameters: $1 = 'it''s, $9 = ''x''', $2 = NULL, $3 = 'cut...', $10 = ''")
	want := map[int]string{1: "it's, $9 = 'x'", 2: Null, 10: ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%#v", got)
	}
}

func FuzzParams(f *testing.F) {
	f.Add("parameters: $1 = 'a', $2 = NULL")
	f.Add("parameters: $1 = '")
	f.Add("parameters: $ = $")
	f.Fuzz(func(t *testing.T, s string) { Params(s) })
}
