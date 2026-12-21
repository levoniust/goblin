package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

// Cloud agents (Claude, ChatGPT) use up a person's paid plan, so the Overlord never uses one by itself. It may ask:
// `ask-cloud HOST KIND "why"` puts one fixed question on the person's screen, and only its Yes opens that launcher, for
// that computer and that job (a new job has a new board, without the old answers). --force does not get around it.

const cloudYes = "Yes, for this job"

// gated: this runs for the Overlord (also when it dropped GOBLIN_LOCAL_ONLY), or somebody asked for local only.
func gated() bool { return localOnly || isOverlord() }

// isCloud: by what the launcher runs too, so a `local: true` left in some computer's goblin.yaml opens nothing.
func isCloud(l core.Launcher) bool {
	c := strings.Fields(strings.ReplaceAll(l.Command, `\`, "/"))
	return !l.IsLocal() || l.Claude || l.IsClaudeCode() || l.Icon == "cloud" ||
		len(c) > 0 && strings.TrimSuffix(filepath.Base(c[0]), ".exe") == "codex"
}

func cloudQuestion(host, label string) string {
	return fmt.Sprintf("May I use %s on %s for this job? It counts toward that plan's limits.", label, host)
}

func allowed(qs []question, host, label string) bool {
	for i := len(qs) - 1; i >= 0; i-- { // the latest answer counts
		if qs[i].State == "answered" && strings.HasPrefix(qs[i].Text, cloudQuestion(host, label)) {
			return qs[i].Option == cloudYes
		}
	}
	return false
}

func cloudAllowed(host, label string) bool {
	if me() == "" {
		return false
	}
	h, path := ownBoard()
	var b struct {
		Closed    bool
		Questions []question
	}
	return call(h, "GET", path, nil, &b) == nil && !b.Closed && allowed(b.Questions, host, label)
}

// cloudStop refuses a cloud launcher the person did not allow for this job (exit 9).
func cloudStop(h *hostRef, ls []core.Launcher, kind string) {
	if !gated() {
		return
	}
	for _, l := range ls {
		if l.Kind == kind && isCloud(l) && !cloudAllowed(h.Name, l.Label) {
			fmt.Fprintf(os.Stderr, "goblin-agent: refused: %s on %s is a paid cloud agent and your user has not allowed it for this job. Use a local model, or ask: goblin-agent ask-cloud %s %s \"<why the local models are not enough>\"\n",
				l.Label, h.Name, h.Name, kind)
			quit(9)
		}
	}
}

// cloudWord: a line for a shell that names a paid agent's program.
var cloudWord = regexp.MustCompile(`(?i)(^|[^\w-])(claude|codex)(\.exe|\.cmd)?($|[^\w-])`)

// cloudStopText: a plain shell is a local launcher, but `claude` typed into it uses the plan just as much.
func cloudStopText(kind, text string) {
	if gated() && shellCloud(kind, text) {
		fmt.Fprintln(os.Stderr, "goblin-agent: refused: that would run a paid cloud agent in a shell. Use a local model, or ask: goblin-agent ask-cloud HOST KIND \"<why the local models are not enough>\"")
		quit(9)
	}
}

func shellCloud(kind, text string) bool { return kind == "shell" && cloudWord.MatchString(text) }

// cloudStopChat: the same for a chat that is already open (typing into it uses the plan just as much).
func cloudStopChat(h *hostRef, id, text string) {
	if !gated() {
		return
	}
	cs, err := chats(h)
	if err != nil {
		die("%v", err)
	}
	for _, c := range cs {
		if c.ID == id || c.Pane == id {
			var ls []core.Launcher
			if err := call(h, "GET", "/api/launchers", nil, &ls); err != nil {
				die("%v", err)
			}
			cloudStop(h, ls, c.Kind)
			cloudStopText(c.Kind, text)
		}
	}
}

// askCloud: ask-cloud HOST KIND WHY.
func askCloud(a []string, wait time.Duration) {
	if len(a) < 4 || strings.TrimSpace(strings.Join(a[3:], " ")) == "" {
		die(`ask-cloud HOST KIND "why the local models are not enough, in plain words"`)
	}
	h := findHost(a[1])
	var ls []core.Launcher
	if err := call(h, "GET", "/api/launchers", nil, &ls); err != nil {
		die("%v", err)
	}
	for _, l := range ls {
		if l.Kind != a[2] {
			continue
		}
		switch {
		case !isCloud(l):
			die("%s on %s is a local agent: no permission needed", l.Label, h.Name)
		case !l.Health.OK(time.Now()):
			die("%s on %s can't be used now: %s", l.Label, h.Name, l.Health.Summary(time.Local))
		case job() == nil:
			die("there is no open job: run goblin-agent plan first")
		case cloudAllowed(h.Name, l.Label):
			fmt.Println("already allowed for this job")
			return
		}
		boardCmd([]string{"ask-tim", cloudQuestion(h.Name, l.Label) + " Why: " + strings.Join(a[3:], " ")},
			[]string{cloudYes, "No, use the local models"}, wait)
		return
	}
	die("no launcher %q on %s (goblin-agent nodes)", a[2], h.Name)
}
