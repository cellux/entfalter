// Package render turns the engine's structured event stream into human or
// machine output. It implements engine.Reporter (for structural final
// outcomes) and engine.EventSink (for leaf lifecycle and operation events) so
// the engine can discover it without coupling the engine to any output policy.
package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"ent/internal/engine"
	"ent/internal/graph"
	"ent/internal/protocol"
)

// DefaultLiveLines is the default number of active leaf lines a terminal
// renderer keeps visible. It is independent from the execution concurrency
// limit.
const DefaultLiveLines = 10

// Mode selects one output policy.
type Mode int

const (
	// ModeAuto selects terminal output on a TTY and logging otherwise.
	ModeAuto Mode = iota
	// ModeTerminal is the live-region terminal renderer.
	ModeTerminal
	// ModeLogging emits one final summary line per started leaf.
	ModeLogging
	// ModeRaw emits the structured event stream as JSONL.
	ModeRaw
)

// ParseMode parses a user-facing mode name.
func ParseMode(s string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return ModeAuto, nil
	case "terminal", "tty":
		return ModeTerminal, nil
	case "log", "logging":
		return ModeLogging, nil
	case "raw", "jsonl":
		return ModeRaw, nil
	default:
		return ModeAuto, fmt.Errorf("unknown ui mode %q (want auto, terminal, log, or raw)", s)
	}
}

func (m Mode) String() string {
	switch m {
	case ModeTerminal:
		return "terminal"
	case ModeLogging:
		return "log"
	case ModeRaw:
		return "raw"
	default:
		return "auto"
	}
}

// Options configures renderer construction.
type Options struct {
	// Mode selects the output policy; ModeAuto resolves from TTY.
	Mode Mode
	// TTY reports whether the output is an interactive terminal.
	TTY bool
	// LiveLines bounds the terminal live region; zero selects DefaultLiveLines.
	LiveLines int
	// Out is the destination; nil selects io.Discard.
	Out io.Writer
	// Now overrides the controller clock; nil selects time.Now.
	Now func() time.Time
	// Color forces ANSI color on or off. When nil, color is enabled iff the
	// output is a TTY and NO_COLOR is unset (and TERM is not "dumb").
	Color *bool
}

// Renderer is the concrete engine.Reporter + engine.EventSink implementation.
// Its mutex is shared with WithTarget views.
type Renderer struct {
	mode      Mode
	mu        *sync.Mutex
	out       io.Writer
	now       func() time.Time
	target    *protocol.NodeRef
	liveLines int
	color     bool

	entries []*activeEntry
	drawn   int
	seq     int64
}

type activeEntry struct {
	node    *graph.Node
	target  *protocol.NodeRef
	message string
	seq     int64
}

// New builds a renderer for opts.
func New(opts Options) *Renderer {
	mode := opts.Mode
	if mode == ModeAuto {
		if opts.TTY {
			mode = ModeTerminal
		} else {
			mode = ModeLogging
		}
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	live := opts.LiveLines
	if live <= 0 {
		live = DefaultLiveLines
	}
	color := false
	switch {
	case opts.Color != nil:
		color = *opts.Color
	case opts.TTY && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb":
		color = true
	}
	return &Renderer{mode: mode, mu: &sync.Mutex{}, out: out, now: now, liveLines: live, color: color}
}

// Mode returns the resolved output mode.
func (r *Renderer) Mode() Mode { return r.mode }

// WithTarget returns a view attributing structural outcomes to target. Event
// target attribution is carried by the engine event itself, so the view shares
// all renderer state.
func (r *Renderer) WithTarget(target *protocol.NodeRef) engine.Reporter {
	return &Renderer{
		mode:      r.mode,
		mu:        r.mu,
		out:       r.out,
		now:       r.now,
		target:    target,
		liveLines: r.liveLines,
	}
}

// NodeOutcome handles structural final outcomes (leaf outcomes arrive as
// node-end events). The terminal and logging renderers deliberately ignore
// them; raw mode emits a machine-readable outcome record.
func (r *Renderer) NodeOutcome(node *graph.Node, outcome engine.NodeOutcome) error {
	if r.mode != ModeRaw {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writeOutcome(node, outcome)
}

// Emit renders one normalized engine event.
func (r *Renderer) Emit(ev engine.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.mode {
	case ModeRaw:
		r.writeEvent(ev)
	case ModeLogging:
		r.loggingEmit(ev)
	case ModeTerminal:
		r.terminalEmit(ev)
	}
}

// Flush releases renderer state. The terminal renderer erases its live region
// so the finished output ends cleanly.
func (r *Renderer) Flush() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mode == ModeTerminal && r.drawn > 0 {
		fmt.Fprintf(r.out, "\x1b[%dA\x1b[J", r.drawn)
		r.drawn = 0
	}
	return nil
}

// ---------------------------------------------------------------------------
// Logging renderer.

// ANSI SGR codes used by the human renderers. They are only emitted when the
// renderer's color gate is on.
const (
	ansiDim     = "2"
	ansiRed     = "31"
	ansiGreen   = "32"
	ansiYellow  = "33"
	ansiMagenta = "35"
	ansiCyan    = "36"
)

// paint wraps text in an SGR sequence when color is enabled; otherwise it is
// an identity function. Empty text is left untouched.
func (r *Renderer) paint(code, text string) string {
	if !r.color || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// statusToken renders the fixed status field: [OK]/[FAILED] for a completed
// leaf and [..] for a still-active one.
func (r *Renderer) statusToken(status string) string {
	switch status {
	case "failed":
		return r.paint(ansiRed, "[FAILED]")
	case "ok":
		return r.paint(ansiGreen, "[OK]")
	default:
		return r.paint(ansiYellow, "[..]")
	}
}

// prefixLine renders the shared human line:
//
//	<TIMESTAMP> [<STATUS>] node=<NODE_NAME> target=<TARGET> — <MESSAGE>
//
// Both completed summaries and in-progress live lines use it; only the status
// token differs. Color styling is applied only when the renderer's color gate
// is on.
func (r *Renderer) prefixLine(ts time.Time, status, node, target, message string) string {
	stamp := r.paint(ansiDim, ts.UTC().Format(time.RFC3339))
	nodeField := r.paint(ansiDim, "node=") + r.paint(ansiCyan, node)
	targetField := r.paint(ansiDim, "target=") + r.paint(ansiMagenta, target)
	dash := r.paint(ansiDim, "—")
	msg := oneLine(message)
	if status == "failed" {
		msg = r.paint(ansiRed, msg)
	}
	return strings.Join([]string{stamp, r.statusToken(status), nodeField, targetField, dash, msg}, " ")
}

// summaryLine is the fixed completed-leaf line shared by the logging and
// terminal renderers.
func (r *Renderer) summaryLine(ev engine.Event) string {
	return r.prefixLine(ev.Timestamp, ev.Status,
		engine.NodeDisplayName(ev.Node), engine.TargetDisplayName(ev.Target), ev.Message)
}

// activeLine is the same prefix for a still-running node, with the [..] status
// token.
func (r *Renderer) activeLine(ev engine.Event) string {
	return r.prefixLine(ev.Timestamp, "",
		engine.NodeDisplayName(ev.Node), engine.TargetDisplayName(ev.Target), ev.Message)
}

func (r *Renderer) loggingEmit(ev engine.Event) {
	// Intermediate progress is deliberately not logged; only the final summary
	// of a leaf that actually ran is emitted.
	if ev.Type != protocol.EventNodeEnd {
		return
	}
	fmt.Fprintln(r.out, r.summaryLine(ev))
}

// ---------------------------------------------------------------------------
// Raw renderer.

type rawEventRecord struct {
	Event      string            `json:"event"`
	Version    int               `json:"version"`
	EventID    int64             `json:"event_id,omitempty"`
	RequestID  int               `json:"request_id,omitempty"`
	Node       *protocol.NodeRef `json:"node,omitempty"`
	Target     *protocol.NodeRef `json:"target,omitempty"`
	Timestamp  string            `json:"timestamp,omitempty"`
	Status     string            `json:"status,omitempty"`
	Template   string            `json:"template,omitempty"`
	Values     map[string]any    `json:"values,omitempty"`
	Message    string            `json:"message,omitempty"`
	Result     any               `json:"result,omitempty"`
	Error      *engine.NodeError `json:"error,omitempty"`
	DurationMS int64             `json:"duration_ms,omitempty"`
}

type outcomeRecord struct {
	Target *protocol.NodeRef `json:"target,omitempty"`
	Node   *protocol.NodeRef `json:"node"`
	Status string            `json:"status"`
	Result any               `json:"result,omitempty"`
	Error  *engine.NodeError `json:"error,omitempty"`
}

// knownEventTypes are the event types this renderer understands. An unknown
// type is forwarded verbatim from the preserved wire line so a future event
// cannot lose fields.
var knownEventTypes = map[string]bool{
	protocol.EventNodeStart:         true,
	protocol.EventNodeEnd:           true,
	protocol.EventOperationStart:    true,
	protocol.EventOperationProgress: true,
	protocol.EventOperationEnd:      true,
}

func (r *Renderer) writeEvent(ev engine.Event) {
	if !knownEventTypes[ev.Type] && len(ev.Raw) > 0 {
		_, _ = r.out.Write(append(append([]byte(nil), ev.Raw...), '\n'))
		return
	}
	nodeRef := &protocol.NodeRef{}
	if ev.Node != nil {
		nodeRef = &protocol.NodeRef{ID: ev.Node.ID, Name: ev.Node.Name}
	}
	rec := rawEventRecord{
		Event:     ev.Type,
		Version:   protocol.EventSchemaVersion,
		EventID:   ev.ID,
		RequestID: ev.RequestID,
		Node:      nodeRef,
		Target:    ev.Target,
		Timestamp: ev.Timestamp.UTC().Format(time.RFC3339),
		Status:    ev.Status,
		Template:  ev.Template,
		Values:    ev.Values,
		Message:   ev.Message,
		Error:     ev.Error,
	}
	if ev.Duration > 0 {
		rec.DurationMS = ev.Duration.Milliseconds()
	}
	if ev.Result != nil {
		projected, err := engine.ProjectValue(ev.Result)
		if err == nil {
			rec.Result = projected
		}
	}
	r.writeJSON(rec)
}

func (r *Renderer) writeOutcome(node *graph.Node, outcome engine.NodeOutcome) error {
	rec := outcomeRecord{
		Node:   &protocol.NodeRef{ID: node.ID, Name: nodeName(node)},
		Status: outcome.Status,
		Error:  outcome.Error,
	}
	if outcome.Result != nil {
		projected, err := engine.ProjectValue(outcome.Result)
		if err != nil {
			return fmt.Errorf("projecting node %d result: %w", node.ID, err)
		}
		rec.Result = projected
	}
	if r.target != nil {
		rec.Target = r.target
	}
	r.writeJSON(rec)
	return nil
}

func (r *Renderer) writeJSON(v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return
	}
	_, _ = r.out.Write(buf.Bytes())
}

func nodeName(node *graph.Node) string {
	if node == nil {
		return ""
	}
	return node.Name
}

// ---------------------------------------------------------------------------
// Terminal renderer.

func (r *Renderer) terminalEmit(ev engine.Event) {
	switch ev.Type {
	case protocol.EventNodeStart:
		r.seq++
		r.entries = append(r.entries, &activeEntry{node: ev.Node, target: ev.Target, message: r.activeLine(ev), seq: r.seq})
		r.redraw()
	case protocol.EventOperationStart, protocol.EventOperationProgress, protocol.EventOperationEnd:
		if e := r.find(ev.Node, ev.Target); e != nil {
			e.message = r.activeLine(ev)
			r.redraw()
		}
	case protocol.EventNodeEnd:
		r.remove(ev.Node, ev.Target)
		// Completed terminal summaries use the same fixed line as logging so the
		// two modes agree on everything except the live region itself.
		r.commit(r.summaryLine(ev))
	}
}

func (r *Renderer) find(node *graph.Node, target *protocol.NodeRef) *activeEntry {
	for _, e := range r.entries {
		if e.node == node && sameRef(e.target, target) {
			return e
		}
	}
	return nil
}

func (r *Renderer) remove(node *graph.Node, target *protocol.NodeRef) {
	out := r.entries[:0]
	for _, e := range r.entries {
		if e.node == node && sameRef(e.target, target) {
			continue
		}
		out = append(out, e)
	}
	r.entries = out
}

func sameRef(a, b *protocol.NodeRef) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ID == b.ID && a.Name == b.Name
}

// redraw rewrites the live region in place.
func (r *Renderer) redraw() {
	lines := r.liveContent()
	var b strings.Builder
	if r.drawn > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", r.drawn)
	}
	b.WriteString("\x1b[J")
	for _, line := range lines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	r.drawn = len(lines)
	_, _ = io.WriteString(r.out, b.String())
}

// liveContent returns the visible live lines: the earliest-started active
// nodes, plus an overflow aggregate when more are active than fit.
func (r *Renderer) liveContent() []string {
	n := len(r.entries)
	visible := n
	if visible > r.liveLines {
		visible = r.liveLines
	}
	out := make([]string, 0, visible+1)
	for i := 0; i < visible; i++ {
		out = append(out, oneLine(r.entries[i].message))
	}
	if n > visible {
		out = append(out, r.paint(ansiDim, fmt.Sprintf("... and %d more active", n-visible)))
	}
	return out
}

// commit prints a completed summary above the live region and redraws.
func (r *Renderer) commit(message string) {
	if r.drawn > 0 {
		fmt.Fprintf(r.out, "\x1b[%dA\x1b[J", r.drawn)
		r.drawn = 0
	}
	fmt.Fprintln(r.out, oneLine(message))
	r.redraw()
}

// oneLine collapses a rendered message to a single terminal line.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

var (
	_ engine.Reporter  = (*Renderer)(nil)
	_ engine.EventSink = (*Renderer)(nil)
)
