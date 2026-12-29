package lag

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTrace(t *testing.T) {
	tr := &Trace{}
	tr.Add(100, 100)
	tr.Add(200, 120)
	tr.Add(300, 110) // a sampling error: replay never goes back
	tr.Add(400, 400)
	for _, c := range []struct{ t, s int64 }{{100, 100}, {150, 110}, {250, 120}, {350, 260}} {
		if s, ok := tr.State(c.t); !ok || s != c.s {
			t.Errorf("State(%d) = %d %v, want %d", c.t, s, ok, c.s)
		}
	}
	if _, ok := tr.State(50); ok {
		t.Error("a time before the trace was accepted")
	}
	if u, ok := tr.CatchUp(121, 250); !ok || u != 400 {
		t.Errorf("CatchUp = %d %v", u, ok)
	}
	if _, ok := tr.CatchUp(500, 250); ok {
		t.Error("caught up with the future")
	}
	if tr.Max() != 180 {
		t.Errorf("Max = %d", tr.Max())
	}
	path := filepath.Join(t.TempDir(), "lag.csv")
	f, _ := os.Create(path)
	if err := tr.Write(f); err != nil {
		t.Fatal(err)
	}
	f.Close()
	back, err := ReadFile(path)
	if err != nil || len(back.T) != 4 || back.S[1] != 120 {
		t.Errorf("%+v %v", back, err)
	}
}

func TestBadTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x")
	for _, s := range []string{"", "a,b\n1,2\n", "h,h\n1,1\n2,x\n", "h,h\n1,-1\n2,3\n"} {
		os.WriteFile(path, []byte(s), 0o600)
		if _, err := ReadFile(path); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}
