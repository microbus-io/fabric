package agentstudio

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/microbus-io/bespa/form"
	"github.com/microbus-io/bespa/widget"
	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/internal/utils"

	yaml "go.yaml.in/yaml/v3"
)

// statusChip renders a status string in a status-appropriate color.
func statusChip(status string) widget.Widget {
	switch status {
	case workflow.StatusCompleted, workflow.StatusRunning:
		return wf.TextStyle(status).WithColorOnPrimary()
	case workflow.StatusFailed, workflow.StatusTerminated, workflow.StatusCancelled:
		return wf.TextStyle(status).WithColorOnError()
	case workflow.StatusInterrupted:
		return wf.TextStyle(status).WithColorOnTertiary()
	case workflow.StatusPending:
		return wf.TextStyle(status).WithColorInverse()
	}
	return wf.Text(status)
}

// isLiveStatus reports whether a flow status indicates the flow may still
// produce updates worth re-rendering. interrupted is included because a
// Resume can transition it back to running while the page is open.
func isLiveStatus(status string) bool {
	switch status {
	case workflow.StatusPending, workflow.StatusRunning, workflow.StatusInterrupted:
		return true
	}
	return false
}

// isForkableStatus reports whether a terminal status accepts foreman.Fork.
// interrupted is excluded: it is not terminal and is recovered via Resume, not Fork.
func isForkableStatus(status string) bool {
	return workflow.IsTerminalStatus(status)
}

func statusOf(o *workflow.FlowOutcome) string {
	if o == nil {
		return ""
	}
	return o.Status
}

func errorOf(o *workflow.FlowOutcome) string {
	if o == nil {
		return ""
	}
	return o.Error
}

// stoppingOf names the stop that was asked of a flow that is still open, or is empty if there is none.
func stoppingOf(o *workflow.FlowOutcome) string {
	switch {
	case o == nil:
		return ""
	case o.Terminating:
		return "terminating"
	case o.Cancelling:
		return "cancelling"
	}
	return ""
}

// stopReasonOf returns the reason given to Terminate or Cancel, whichever stopped the flow.
func stopReasonOf(o *workflow.FlowOutcome) string {
	if o == nil {
		return ""
	}
	if o.TerminateReason != "" {
		return o.TerminateReason
	}
	return o.CancelReason
}

// formatDelta returns the elapsed time from origin to t, as a short signed
// string like "+56ms", "+2.1s", "+1m4s", or "0" for the origin row.
func formatDelta(t, origin time.Time) string {
	if t.IsZero() || origin.IsZero() {
		return ""
	}
	d := t.Sub(origin)
	if d == 0 {
		return "0"
	}
	sign := "+"
	if d < 0 {
		sign = "-"
		d = -d
	}
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%s%dus", sign, d/time.Microsecond)
	case d < time.Second:
		return fmt.Sprintf("%s%dms", sign, d/time.Millisecond)
	case d < time.Minute:
		return fmt.Sprintf("%s%.1fs", sign, d.Seconds())
	case d < time.Hour:
		m := int(d / time.Minute)
		s := int((d % time.Minute) / time.Second)
		return fmt.Sprintf("%s%dm%ds", sign, m, s)
	default:
		h := int(d / time.Hour)
		m := int((d % time.Hour) / time.Minute)
		return fmt.Sprintf("%s%dh%dm", sign, h, m)
	}
}

// expandable returns the widgets that render value with a "More" /
// "Less" toggle when it is longer than 384 bytes.
func expandable(r *http.Request, stateKey, value string, style func(s string) any) []any {
	if len(value) <= 384 {
		return []any{style(value)}
	}
	collapsed := wf.StateOf(r).Get(stateKey) == ""
	short := utils.TruncateString(value, 256)
	shortChildren := []any{""}
	fullChildren := []any{""}
	if collapsed {
		shortChildren = []any{style(short), " "}
	} else {
		fullChildren = []any{style(value), " "}
	}
	return []any{
		wf.Collection(shortChildren...).HideIfNotEq(r, stateKey, "").RedrawIfChanged(r, stateKey),
		wf.Link("?"+stateKey+"=1").Add(wf.HTMLUnsafe("More &raquo;"), wf.Collection(wf.HTMLUnsafe("&nbsp;"), "(", (len(value)+512)/1024, " KB)").HideIf(len(value) < 1024)).HideIfNotEq(r, stateKey, "").RedrawIfChanged(r, stateKey),
		wf.Collection(fullChildren...).HideIfEq(r, stateKey, "").RedrawIfChanged(r, stateKey),
		wf.Link("?"+stateKey+"=").Add(wf.HTMLUnsafe("&laquo; Less")).HideIfEq(r, stateKey, "").RedrawIfChanged(r, stateKey),
	}
}

// stateKeyFor builds a URL-safe state variable name from a prefix and a
// JSON state field name.
func stateKeyFor(prefix, k string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('_')
	for _, c := range k {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// stateField builds a form row for one state key. The left side shows the key
// name and a CopyToClipboard icon that copies "name: value" verbatim; the right
// side shows the value through the expandable "Show more" toggle.
func stateField(r *http.Request, stateKey, name, value string, style func(s string) any) any {
	return wf.Field().
		AddLeft(name, " ", wf.CopyToClipboard(name+": "+value)).
		AddRight(expandable(r, stateKey, value, style)...)
}

// stateMap returns the fields of a flow's state, each as the JSON it is stored as, so that a large number shows with all
// its digits. A deleted field is left out.
func stateMap(s workflow.State) map[string]jsontext.Value {
	m := make(map[string]jsontext.Value, s.Len())
	for name := range s.Names() {
		if !s.IsDeleted(name) {
			m[name] = s.GetJSON(name)
		}
	}
	return m
}

// outputMap returns the fields of the state after a step made its changes.
func outputMap(state workflow.State, changes workflow.State) map[string]jsontext.Value {
	m := stateMap(state)
	for name := range changes.Names() {
		if changes.IsDeleted(name) {
			delete(m, name)
		} else {
			m[name] = changes.GetJSON(name)
		}
	}
	return m
}

// flowDuration is the wall-clock time a listed flow has been running, from StartedAt to UpdatedAt.
func flowDuration(f foremanapi.FlowSummary) time.Duration {
	if f.StartedAt.IsZero() || f.UpdatedAt.IsZero() {
		return 0
	}
	d := f.UpdatedAt.Sub(f.StartedAt)
	if d < 0 {
		return 0
	}
	return d
}

// renderStateForm builds a Form with one field per key in m (sorted). The keys for which dim returns true are dimmed.
func renderStateForm(r *http.Request, prefix string, m map[string]jsontext.Value, dim func(k string) bool) *form.FormWidget {
	stateForm := wf.Form()
	for _, k := range slices.Sorted(maps.Keys(m)) {
		style := func(s string) any { return wf.Text(s) }
		if dim != nil && dim(k) {
			style = func(s string) any { return wf.TextStyle(s).WithColorDeemphasized() }
		}
		stateForm.Add(stateField(r, stateKeyFor(prefix, k), k, jsonValueString(m[k]), style))
	}
	return stateForm
}

// stateUnavailable stands in for the form of a state that could not be read.
func stateUnavailable() *form.FormWidget {
	return wf.Form().Add(wf.TextStyle("The state is not available").WithColorDeemphasized())
}

// jsonValueString renders a JSON value as a display string: the text of a string, and compact JSON otherwise.
func jsonValueString(v jsontext.Value) string {
	if v.Kind() == '"' {
		var s string
		err := json.Unmarshal(v, &s)
		if err == nil {
			return s
		}
	}
	v = v.Clone()
	_ = v.Compact()
	return string(v)
}

// embedPage returns a widget that embeds the page that the handler draws at the URL, or what went wrong if it fails.
func embedPage(r *http.Request, url string, handler func(w http.ResponseWriter, r *http.Request) error) widget.Widget {
	return wf.EmbedHandler(func(w http.ResponseWriter, r *http.Request) {
		err := handler(w, r)
		if err != nil {
			_ = wf.Page().Add(
				wf.AppBar("Error"),
				wf.TextStyle(err.Error()).WithColorError(),
			).Draw(w, r)
		}
	}, r, "GET", url, nil)
}

// stateForm describes a page with a form that takes a state in JSON or YAML and acts on a flow with it.
type stateForm struct {
	title  string
	label  string
	button string
	opener string                          // The state variable of the parent page that opens the form
	fields []any                           // The fields to show above the state, if any
	commit func(state any) (string, error) // Returns the key of the flow to go to
}

// drawStateForm draws the page of the form, or acts on what was submitted and redirects to the page of the flow.
func drawStateForm(w http.ResponseWriter, r *http.Request, f stateForm) (err error) {
	stateInput := wf.InputText("state", "").
		WithRows(15).
		WithWidth("100%").
		WithTrimSpaces(false)
	inputForm := wf.Form().Add(f.fields...).Add(
		wf.Field().AddLeft(f.label).AddRight(stateInput),
		wf.ButtonText("").WithHref("^?"+f.opener+"=").Add("Cancel"),
		wf.ButtonFilled("submit").Add(f.button),
	)

	var errMsg string
	if inputForm.ReadyToCommit(r) {
		var flowKey string
		state, err := parseStateRaw(stateInput.Value(r))
		if err == nil {
			flowKey, err = f.commit(state)
		}
		if err == nil {
			wf.Redirect(w, r, "~/"+Hostname+"/flows/"+url.PathEscape(flowKey))
			return nil
		}
		errMsg = err.Error()
	}

	page := wf.Page().Add(
		wf.AppBar(f.title),
		// Always in the page, so that the browser has an element to replace when the form is submitted
		wf.TextStyle(errMsg).WithColorError().HideIf(errMsg == "").RedrawIf(true),
		inputForm,
	)
	return errors.Trace(page.Draw(w, r))
}

type flatStep struct {
	step  foremanapi.FlowStep
	depth int // subgraph nesting depth; 0 for root-flow steps
}

// flattenSteps walks SubHistory and returns leaf steps with their nesting depth.
// Subgraph wrapper steps are dropped; their child steps carry the meaningful timing.
func flattenSteps(steps []foremanapi.FlowStep, depth int) []flatStep {
	out := make([]flatStep, 0, len(steps))
	for _, s := range steps {
		if s.Subgraph && len(s.SubHistory) > 0 {
			out = append(out, flattenSteps(s.SubHistory, depth+1)...)
			continue
		}
		out = append(out, flatStep{step: s, depth: depth})
	}
	return out
}

// findStep returns the step with the key, looking in subgraphs too, or nil if there is none.
func findStep(steps []foremanapi.FlowStep, stepKey string) *foremanapi.FlowStep {
	for i := range steps {
		if steps[i].StepKey == stepKey {
			return &steps[i]
		}
		found := findStep(steps[i].SubHistory, stepKey)
		if found != nil {
			return found
		}
	}
	return nil
}

// countSteps recursively counts steps including SubHistory.
func countSteps(steps []foremanapi.FlowStep) int {
	n := 0
	for _, s := range steps {
		n++
		if s.Subgraph && len(s.SubHistory) > 0 {
			n += countSteps(s.SubHistory)
		}
	}
	return n
}

// parseStateRaw parses a textarea payload as JSON first and falls back to
// YAML on failure. Empty input returns (nil, nil) so an empty form means
// "no initial state".
func parseStateRaw(raw string) (any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	// JSON is kept as it is, so that a large number keeps its digits
	jsonErr := json.Unmarshal([]byte(raw), new(jsontext.Value))
	if jsonErr == nil {
		return jsontext.Value(raw), nil
	}
	var v any
	yamlErr := yaml.Unmarshal([]byte(raw), &v)
	if yamlErr == nil {
		return v, nil
	}
	return nil, errors.New("state is neither valid JSON (%s) nor YAML (%s)", jsonErr.Error(), yamlErr.Error())
}
