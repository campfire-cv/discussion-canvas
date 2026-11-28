// Package prompts holds the LLM prompts as Markdown files embedded in the
// binary. Edit the .md files, not Go strings.
package prompts

import (
	"bytes"
	"embed"
	"strings"
	"text/template"
)

//go:embed *.md
var files embed.FS

// System returns the agent loop's system prompt.
func System() string { return mustRead("system.md") }

// Turn is the data rendered into turn.md for each agent turn.
type Turn struct {
	Context        string
	ActiveTopic    string
	Topics         []TopicLine
	Visualizations []VizLine
	UserFocus      string
	Earlier        []string // recent transcript lines already seen
	New            []string // transcript lines since the last turn
}

type TopicLine struct {
	ID, Title, Status string
	VizIDs            []string
}

type VizLine struct {
	ID, Kind, Title, TopicID string
	Version                  int
	Placement                string // e.g. "x=40 y=60 640x400, collapsed"; empty if not placed yet
}

var turnTmpl = template.Must(template.New("turn.md").
	Funcs(template.FuncMap{"join": strings.Join}).
	Parse(mustRead("turn.md")))

// RenderTurn renders the per-turn user message.
func RenderTurn(t Turn) (string, error) {
	var b bytes.Buffer
	if err := turnTmpl.Execute(&b, t); err != nil {
		return "", err
	}
	return b.String(), nil
}

func mustRead(name string) string {
	b, err := files.ReadFile(name)
	if err != nil {
		panic("prompts: " + err.Error())
	}
	return string(b)
}
