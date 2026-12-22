// Package task holds a docket task and the rules that move it between states.
// Everything here is pure: no I/O, no clock reads, so the rules need no fakes.
package task

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

type State string

const (
	Todo      State = "todo"      // an idea, waits for someone to start it
	Queued    State = "queued"    // starts when a slot is free
	Running   State = "running"   // a worker has it
	Review    State = "review"    // a reviewer has it
	Ready     State = "ready"     // waits for the person's accept
	Done      State = "done"      // accepted
	Failed    State = "failed"    // an agent died or stalled
	Cancelled State = "cancelled" // stopped by someone
)

// Start says what happens to a new task.
type Start string

const (
	Manual Start = "manual" // stays todo
	Next   Start = "next"   // queued, ahead of auto tasks
	Auto   Start = "auto"   // queued
)

func (s Start) Valid() bool { return s == Manual || s == Next || s == Auto }

type Level string

const (
	Blocker Level = "blocker"
	Major   Level = "major"
	Minor   Level = "minor"
)

func (l Level) Valid() bool { return l == Blocker || l == Major || l == Minor }

// FindingState is where a finding stands: open until a reviewer marks it.
type FindingState string

const (
	FindingOpen    FindingState = "open"
	FindingFixed   FindingState = "fixed"
	FindingWontfix FindingState = "wontfix"
)

func (s FindingState) Valid() bool {
	return s == FindingOpen || s == FindingFixed || s == FindingWontfix
}

// Finding has an id, stable for the task's life ("F3"), and a state. Checked
// is the last round whose reviewer looked at it.
type Finding struct {
	ID       int          `json:"id"`
	Level    Level        `json:"level"`
	Text     string       `json:"text"`
	Round    int          `json:"round"`
	State    FindingState `json:"state"`
	Evidence string       `json:"evidence,omitempty"`
	Checked  int          `json:"checked"`
}

// Upgrade gives findings stored before ids and states an id and a state, so
// every reader sees the same shape. Those of an earlier round count as fixed:
// nobody was asked to track them, and a reviewer running under the old brief
// must never have its verdict refused for them. This round's stay open.
// Source and BenchOf need no upgrade: a row stored before they existed
// unmarshals to "", which reads as a task a person added, not a replay.
func (t Task) Upgrade() Task {
	t.Findings = slices.Clone(t.Findings)
	for i := range t.Findings {
		if t.Findings[i].ID == 0 {
			t.Findings[i].ID = i + 1
			t.Findings[i].Checked = t.Findings[i].Round
			if t.Findings[i].Round < t.Round {
				t.Findings[i].State = FindingFixed
				t.Findings[i].Evidence = "stored before findings had states"
			}
		}
		if t.Findings[i].State == "" {
			t.Findings[i].State = FindingOpen
		}
	}
	return t
}

// OpenFindings are the findings no review has marked fixed or wontfix.
func (t Task) OpenFindings() []Finding {
	var out []Finding
	for _, f := range t.Findings {
		if f.State == FindingOpen {
			out = append(out, f)
		}
	}
	return out
}

type Task struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Machine   string    `json:"machine"`
	Title     string    `json:"title"`
	Prompt    string    `json:"prompt"`
	Source    string    `json:"source,omitempty"`   // where the task came from: "automation:<name>/<id>"; "" when a person added it
	BenchOf   string    `json:"bench_of,omitempty"` // the original task's id when this is a replay of it; "" otherwise
	State     State     `json:"state"`
	Start     Start     `json:"start"`
	Agent     string    `json:"agent"`
	Model     string    `json:"model"`
	Effort    string    `json:"effort"`
	Review    bool      `json:"review"`
	Round     int       `json:"round"`  // reviews started so far
	Rounds    int       `json:"rounds"` // fix rounds a review may ask for
	MustFix   []Level   `json:"must_fix"`
	Base      string    `json:"base"` // branch the work starts from and merges into
	Branch    string    `json:"branch"`
	PR        string    `json:"pr"`       // its pull request URL, when the repo uses them
	PRState   string    `json:"pr_state"` // "merged", "newer" (merged, but the branch holds more) or "closed" once tick saw it so; "" while open or unknown
	Worktree  string    `json:"worktree"`
	Terminal  string    `json:"terminal"`   // the worker's
	Reviewer  string    `json:"reviewer"`   // the current reviewer's terminal
	After     []string  `json:"after"`      // tasks that must be done before this one starts
	Status    string    `json:"status"`     // always about the current state: each move rewrites it
	Idle      bool   `json:"idle"`       // running, but its worker has been idle for idle_after
	IdleSince string `json:"idle_since"` // when tick first saw the worker idle
	// Watchdog fields: set by watchStall in cli.go, never by a transition.
	SessionStart string `json:"session_start,omitempty"` // when the current agent session began
	LastProgress string `json:"last_progress,omitempty"` // last observed progress timestamp
	WatchSig     string `json:"watch_sig,omitempty"`     // signature of last observed state
	Proof     string    `json:"proof"`
	Findings  []Finding `json:"findings"`
	Feedback  []string  `json:"feedback"`
	BaseHead  string    `json:"base_head"` // the base's commit at the last ready: "moved since the review"
	Heads     []string  `json:"heads"`     // the branch's commit at each ready: "since the last review"
	Created   string    `json:"created"`
	Updated   string    `json:"updated"`
}

// PRStates are the values PRState can hold besides "" (open or unknown).
var PRStates = []string{"merged", "newer", "closed"}

// AskPrefix starts a status in which a worker asks the person a question.
const AskPrefix = "needs you:"

// NeedsYou says why the person must act on the task, or "" when nothing waits
// on them. An agent waiting for a reply is herdr's to know, except one that
// says so itself with a "needs you:" status.
// A pull request merged or closed behind a live task's back is the person's
// to settle: accept the task, or cancel it.
func (t Task) NeedsYou() string {
	if t.State == Running || t.State == Ready {
		switch t.PRState {
		case "merged":
			return "accept"
		case "closed":
			return "closed"
		case "newer":
			return "newer"
		}
	}
	switch t.State {
	case Ready:
		return "accept"
	case Failed:
		return "failed"
	case Running, Review:
		if strings.HasPrefix(t.Status, AskPrefix) {
			return "reply"
		}
		if t.Idle {
			return "idle"
		}
	}
	return ""
}

// Active reports whether the task holds a slot (an agent is working on it).
func (t Task) Active() bool { return t.State == Running || t.State == Review }

// ErrTransition is returned when a command does not apply to a task's state.
var ErrTransition = errors.New("transition not allowed")

func refuse(t Task, what string) error {
	return fmt.Errorf("%w: %s %s while %s", ErrTransition, what, t.ID, t.State)
}

// move puts t in state to with a status that says so: a worker's last words
// never outlive the state they were about.
func (t Task) move(to State, status string) Task {
	t.State, t.Status, t.Idle, t.IdleSince, t.PRState = to, status, false, "", ""
	t.SessionStart, t.LastProgress, t.WatchSig = "", "", ""
	return t
}

// Queue puts a todo task, or a failed one to retry, in the queue.
func (t Task) Queue(next bool) (Task, error) {
	if t.State != Todo && t.State != Failed {
		return t, refuse(t, "start")
	}
	t = t.move(Queued, "") // a failure's reason goes with it
	if next {
		t.Start = Next
	} else {
		t.Start = Auto
	}
	return t, nil
}

func (t Task) Begin() (Task, error) {
	if t.State != Queued {
		return t, refuse(t, "begin")
	}
	return t.move(Running, ""), nil
}

func (t Task) SetStatus(msg string) (Task, error) {
	if t.State != Running {
		return t, refuse(t, "status")
	}
	t.Status, t.Idle, t.IdleSince = msg, false, "" // it is working: it just spoke
	t.LastProgress, t.WatchSig = "", ""            // progress: reset watchdog tracking
	return t, nil
}

// Finish is the worker saying it is done: review when on, else ready.
func (t Task) Finish(proof string) (Task, error) {
	if t.State != Running {
		return t, refuse(t, "ready")
	}
	t.Proof = proof
	if !t.Review {
		return t.move(Ready, "ready to accept"), nil
	}
	t.Round++
	return t.move(Review, fmt.Sprintf("in review, round %d", t.Round)), nil
}

func (t Task) AddFinding(l Level, text string) (Task, error) {
	if t.State != Review {
		return t, refuse(t, "finding")
	}
	t.Findings = append(slices.Clone(t.Findings), Finding{
		ID: len(t.Findings) + 1, Level: l, Text: text, Round: t.Round, State: FindingOpen, Checked: t.Round,
	})
	return t, nil
}

// Resolve is the reviewer's call on a finding of an earlier round: still open,
// fixed or wontfix, with the evidence from the current diff.
func (t Task) Resolve(id int, st FindingState, evidence string) (Task, error) {
	if t.State != Review {
		return t, refuse(t, "resolve")
	}
	t.Findings = slices.Clone(t.Findings)
	for i, f := range t.Findings {
		if f.ID != id {
			continue
		}
		if f.Round >= t.Round {
			return t, fmt.Errorf("F%d is from this round: resolve only earlier findings", id)
		}
		t.Findings[i].State, t.Findings[i].Evidence, t.Findings[i].Checked = st, evidence, t.Round
		return t, nil
	}
	return t, fmt.Errorf("%s has no finding F%d", t.ID, id)
}

// Verdict ends a review. A fail sends the task back to its worker while
// a finding the task must fix is still open (this round's or an earlier one's)
// and a fix round is left; past the cap the task goes to the person with its
// findings. A pass over such a finding is refused.
func (t Task) Verdict(pass bool) (Task, error) {
	if t.State != Review {
		return t, refuse(t, "verdict")
	}
	var unchecked []string
	for _, f := range t.Findings {
		if f.State == FindingOpen && f.Checked < t.Round {
			unchecked = append(unchecked, fmt.Sprintf("F%d", f.ID))
		}
	}
	if len(unchecked) > 0 {
		return t, fmt.Errorf("verdict: mark %s fixed, wontfix or open first (resolve)", strings.Join(unchecked, ", "))
	}
	if pass && t.Blocking() {
		return t, errors.New("verdict: pass refused while a finding the task must fix is open: fail, or resolve it")
	}
	if !pass && t.Round <= t.Rounds && t.Blocking() {
		return t.move(Running, fmt.Sprintf("fixing review round %d", t.Round)), nil
	}
	return t.move(Ready, "ready to accept"), nil
}

// Blocking says a finding the task must fix is still open.
func (t Task) Blocking() bool {
	for _, f := range t.Findings {
		if f.State == FindingOpen && slices.Contains(t.MustFix, f.Level) {
			return true
		}
	}
	return false
}

// IsReplay reports whether t replays another task's work (BenchOf set).
func (t Task) IsReplay() bool { return t.BenchOf != "" }

// Accept also takes a running task whose pull request was merged elsewhere.
// A replay is never accepted: it is never merged; cancel it when done.
func (t Task) Accept() (Task, error) {
	if t.IsReplay() {
		return t, fmt.Errorf("%w: %s is a replay of %s, it is never merged; cancel it when you are done comparing", ErrTransition, t.ID, t.BenchOf)
	}
	if t.State != Ready && !(t.State == Running && t.PRState == "merged") {
		return t, refuse(t, "accept")
	}
	return t.move(Done, "accepted"), nil
}

func (t Task) Reject(feedback string) (Task, error) {
	if t.State != Ready {
		return t, refuse(t, "reject")
	}
	t.Feedback = append(t.Feedback, feedback)
	return t.move(Running, "sent back: "+feedback), nil
}

// Fail ends an active or queued task that cannot go on, saying why.
func (t Task) Fail(why string) (Task, error) {
	if !t.Active() && t.State != Queued {
		return t, refuse(t, "fail")
	}
	return t.move(Failed, why), nil
}

func (t Task) Cancel() (Task, error) {
	if t.State == Done || t.State == Cancelled {
		return t, refuse(t, "cancel")
	}
	return t.move(Cancelled, "cancelled"), nil
}

// WaitingOn returns the ids of the tasks t must wait for: those listed in
// After that are not done, among all. A task is not started while it has any.
func (t Task) WaitingOn(all []Task) []string {
	out := []string{}
	for _, id := range t.After {
		if !slices.ContainsFunc(all, func(d Task) bool { return d.ID == id && d.State == Done }) {
			out = append(out, id)
		}
	}
	return out
}

// ToStart picks which queued tasks begin, given the active count and the slot
// limit: next before auto, then oldest first. A task waiting on others is
// skipped. tasks must be in creation order.
func ToStart(tasks []Task, max int) []Task {
	free := max
	var queued []Task
	for _, t := range tasks {
		if t.Active() {
			free--
		}
		if t.State == Queued {
			queued = append(queued, t)
		}
	}
	queued = slices.DeleteFunc(queued, func(t Task) bool { return len(t.WaitingOn(tasks)) > 0 })
	if free <= 0 {
		return nil
	}
	slices.SortStableFunc(queued, func(a, b Task) int {
		return rank(a) - rank(b)
	})
	return queued[:min(free, len(queued))]
}

func rank(t Task) int {
	if t.Start == Next {
		return 0
	}
	return 1
}

// Prefix makes a task id prefix from a repo folder name: the initials of its
// words ("frk_portal" → "FP"), or its first two letters for a single word.
func Prefix(folder string) string {
	words := strings.FieldsFunc(folder, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var b strings.Builder
	switch len(words) {
	case 0:
		return "T"
	case 1:
		rs := []rune(words[0])
		b.WriteString(string(rs[:min(2, len(rs))]))
	default:
		for _, w := range words {
			b.WriteRune([]rune(w)[0])
		}
	}
	return strings.ToUpper(b.String())
}

// Pilot is one repo's autopilot and captain.
type Pilot struct {
	On        bool   `json:"on"`
	Every     string `json:"every"` // "" : the config's
	Direction string `json:"direction"`
	Captain   string `json:"captain"` // the captain autopilot wakes: its terminal
	// Captains is the captain each herdr space opened, by space id.
	Captains map[string]string `json:"captains,omitempty"`
	Pending  []string          `json:"pending"` // why it should wake, not yet delivered
	LastWake string            `json:"last_wake"`
	Progress string            `json:"progress"` // the captain's own note
}

// Slug is title in lower-case words joined by dashes, at most 40 characters.
func Slug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// Event is one transition of a task, as the captain reads it. To is a state,
// or "idle" for a running task whose worker has stopped.
type Event struct {
	ID     int    `json:"id"`
	At     string `json:"at"`
	Repo   string `json:"repo"`
	Task   string `json:"task"`
	From   string `json:"from"`
	To     string `json:"to"`
	Round  int    `json:"round"`
	Reason string `json:"reason"`
}
