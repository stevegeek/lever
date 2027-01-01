package host

import (
	"context"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
)

type questionReader func(ctx context.Context, ref string) (bool, error)

// checkQuestions names the running agents whose claude waits for an answer
// in its terminal: a question at its start, or a menu somebody left open.
// Messages to such an agent stay in the queue. Only yes or no leaves the
// container.
func checkQuestions(ctx context.Context, project string, agents []string, list agentLister, asks questionReader) checkResult {
	const check = "agent questions"
	if list == nil || asks == nil {
		return checkResult{check, true, "not checked", ""}
	}
	recs, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	var open, unread []string
	checked := 0
	for _, name := range agents {
		rec := agentrt.FindAgent(recs, name)
		if rec == nil || !agentrt.ContainerLive(rec.ContainerStatus) {
			continue
		}
		q, err := asks(ctx, jail.ContainerName(projectKey(project), name))
		switch {
		case err != nil:
			unread = append(unread, name+" ("+jail.ProbeErrorClass(err)+")")
		case q:
			open = append(open, name)
		default:
			checked++
		}
	}
	tail := ""
	if len(unread) > 0 {
		tail = "not checked (unreadable): " + strings.Join(unread, ", ")
	}
	switch {
	case len(open) > 0:
		detail := "a question waits for an answer in the terminal of " + strings.Join(open, ", ") + "; messages stay queued until then"
		if tail != "" {
			detail += "; " + tail
		}
		return warnResult(check, detail, "answer it there: `lever attach NAME` (no name for the manager), or the chat page's terminal")
	case checked == 0 && tail == "":
		return checkResult{check, true, "no running agent", ""}
	case checked == 0:
		return checkResult{check, true, tail, ""}
	case tail != "":
		return checkResult{check, true, "none; " + tail, ""}
	}
	return checkResult{check, true, "none", ""}
}
