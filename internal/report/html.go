package report

import "io"

// WriteHTML writes a self-contained page.
func (r *Report) WriteHTML(w io.Writer) error { _, err := io.WriteString(w, "todo"); return err }
