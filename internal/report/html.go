package report

import (
	_ "embed"
	"html/template"
	"io"
)

//go:embed report.html
var page string

var tmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"pct": pct, "ms": msText, "est": estimate,
	"share": share,
	"dur":   func(s float64) string { return dur(int64(s * 1e6)) },
	// The sweep chart is 420 units wide for 100%.
	"x":    func(v float64) float64 { return v * 420 },
	"y":    func(i int) int { return i * 34 },
	"add":  func(a, b float64) float64 { return a + b },
	"iadd": func(a, b int) int { return a + b },
	"sub":  func(a, b float64) float64 { return a - b },
}).Parse(page))

// WriteHTML writes a page that needs no other file and no network.
func (r *Report) WriteHTML(w io.Writer) error { return tmpl.Execute(w, r) }
