package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Hellblazer704/stale-reads/internal/history"
	"github.com/Hellblazer704/stale-reads/internal/lag"
	"github.com/Hellblazer704/stale-reads/internal/pglog"
)

func sample(t *testing.T, opt Options) *Report {
	t.Helper()
	var e []pglog.Entry
	at := int64(1_000_000)
	add := func(sql string) {
		at += 5000
		e = append(e, pglog.Entry{T: at, Dur: 1000, HasDur: true, Session: "a", SQL: sql})
	}
	for i := 0; i < 400; i++ {
		if i%4 == 0 {
			add(fmt.Sprintf("update t set secret_plan='%d' where id=%d", i, i%3))
		}
		add(fmt.Sprintf("select secret_plan from t where id=%d and k='private value'", i%3))
		add("select name from towns where id=1")
	}
	h, err := history.Build(e, history.Options{Identity: "session"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Build(h, pglog.Stats{}, lag.Constant(20_000), opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStickyMeetsTarget(t *testing.T) {
	r := sample(t, Options{Target: 0.01, Identity: "session"})
	if len(r.Policies) != 3 || r.Policies[1].Name != "sticky" {
		t.Fatalf("%+v", r.Policies)
	}
	if r.Policies[0].OwnMissing.High <= 0.01 || r.Policies[1].OwnMissing.High > 0.01 || r.Policies[2].OwnMissing.High != 0 {
		t.Errorf("%+v", r.Policies)
	}
}

func TestOutputsHoldNoLiterals(t *testing.T) {
	for _, sql := range []bool{false, true} {
		r := sample(t, Options{Target: 0.01, Identity: "session", ShowSQL: sql})
		var text, html, routes bytes.Buffer
		if r.WriteText(&text, 10) != nil || r.WriteHTML(&html) != nil || r.WriteRoutes(&routes) != nil {
			t.Fatal("write failed")
		}
		js, _ := json.Marshal(r)
		for _, out := range []string{text.String(), html.String(), string(js), routes.String()} {
			if strings.Contains(out, "private value") {
				t.Error("a literal leaked")
			}
			if !sql && strings.Contains(out, "secret_plan") {
				t.Error("query text shown without --show-sql")
			}
		}
		if !strings.Contains(routes.String(), "towns") || strings.Contains(routes.String(), `"t"`) {
			t.Errorf("wrong routes: %s", routes.String())
		}
	}
}

func TestLogShorterThanLag(t *testing.T) {
	h, _ := history.Build([]pglog.Entry{{T: 1e6, SQL: "select 1", Session: "a"}, {T: 2e6, SQL: "select 1", Session: "a"}}, history.Options{})
	if _, err := Build(h, pglog.Stats{}, lag.Constant(5e6), Options{}); err == nil {
		t.Error("a log shorter than the lag was judged")
	}
}
