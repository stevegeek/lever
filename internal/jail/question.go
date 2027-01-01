package jail

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// questionFn is the shell function question: true when claude's screen in
// tmux target $1 shows a question or a menu and not its input box. A paste
// there answers it: Enter takes the choice that is marked.
//
// The input box is a line that starts with the prompt sign between two
// rules, and nothing else at the left edge in between. A question has no
// box, and the prompt sign marks a choice: an indented one, or one at the
// left edge with an indented line next to it. Nothing below it starts at the
// left edge.
//
// Both must hold, so a Claude Code that draws its box in another way still
// gets its messages: its box, or its answer, is at the left edge below the
// messages on the screen, which carry the prompt sign too. The screen is the
// agent's own and is only matched; nothing of it is printed.
const questionFn = `question() {
  tmux -u capture-pane -p -t "$1" 2>/dev/null | awk '
function ind(s) { return match(s, /[^ ]/) ? RSTART - 1 : -1 }
{ l[NR] = $0 }
END {
  for (i = 1; i < NR; i++) {
    if (l[i] !~ /^───/ || l[i+1] !~ /^(❯|!)/) continue
    for (j = i + 2; j <= NR; j++) {
      if (l[j] ~ /^───/) exit 1
      if (l[j] ~ /^[^ ]/) break
    }
  }
  for (i = NR; i > 0; i--) {
    if (l[i] !~ /^ *❯ +[^ ]/) { if (l[i] ~ /^[^ ]/) exit 1; continue }
    if (l[i] ~ /^ /) exit 0
    if (l[i] ~ /^❯ +\[lever:/) exit 1
    c = 2
    for (j = i + 1; j <= NR && ind(l[j]) < 0; j++);
    if (j <= NR && ind(l[j]) >= c && l[j] !~ /^ *⎿/) exit 0
    for (j = i - 1; j > 0 && ind(l[j]) < 0; j--);
    if (j > 0 && ind(l[j]) >= c && l[j] !~ /^ *⎿/) exit 0
    exit 1
  }
  exit 1
}'
}`

// questionScript answers AsksQuestion with one of two fixed words.
const questionScript = questionFn + `
tmux has-session -t lever:agent 2>/dev/null || exit 4
if question lever:agent; then echo question; else echo none; fi`

// ErrQuestionShape is AsksQuestion's answer for output it does not know.
var ErrQuestionShape = errors.New("reading claude's screen: unexpected output")

// AsksQuestion reports whether claude in container ref waits for an answer
// to a question or a menu in its terminal, where a message would answer it.
// Only one of two fixed words leaves the container.
func (p AgentProbe) AsksQuestion(ctx context.Context, ref string) (bool, error) {
	if err := checkRef(ref); err != nil {
		return false, fmt.Errorf("reading claude's screen: %w", err)
	}
	ctx, cancel := BoundAgentExec(ctx)
	defer cancel()
	res, err := runGuestBounded(ctx, p.R, "podman", "exec", "--user", AgentUser, ref, "sh", "-c", questionScript, "lever-question")
	if err != nil {
		if !errors.Is(err, proc.ErrOutputLimit) && (notRunning(res.Stderr) || noSuchContainer(res.Stderr)) {
			return false, fmt.Errorf("reading claude's screen in %s: %w", ref, ErrNotRunning)
		}
		return false, fmt.Errorf("reading claude's screen in %s: %w", ref, probeFailure(ctx, err, res))
	}
	switch res.Stdout {
	case "question\n":
		return true, nil
	case "none\n":
		return false, nil
	}
	return false, fmt.Errorf("reading claude's screen in %s: %w", ref, ErrQuestionShape)
}
