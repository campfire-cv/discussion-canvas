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

// SVGComposition returns the planner prompt for a single SVG request.
func SVGComposition() string { return mustRead("svg-composition.md") }

// HTMLVisualizer returns the planner prompt for progressive HTML page visualizations.
func HTMLVisualizer() string { return mustRead("html-visualizer.md") }

// Infographic returns the planner prompt for structured D3 infographic visualizations.
func Infographic() string { return mustRead("infographic.md") }

// Turn is the data rendered into turn.md for each agent turn.
type Turn struct {
	Context        string
	ActiveTopic    string
	Topics         []TopicLine
	Visualizations []VizLine
	UserFocus      string
	// Document is set on the turn that answers a dropped document.
	Document *Document
	Research []TopicContext // context files for the topics in play (active, user-focused)
	Earlier  []string       // conversation timeline already seen (transcript + canvas changes)
	New      []string       // timeline lines since the last turn
	// StillSpeaking is what someone is saying right now, unfinished (the live
	// partial transcript) when the turn started mid-sentence.
	StillSpeaking string
	// ActOnUnfinished: don't wait for the sentence to finish — act on what is
	// already clear (agent.Config.WaitForSpeaker off).
	ActOnUnfinished bool
}

// Document is a document the user dropped on the canvas, as the model reads
// it: extracted Text, or (Text empty) the file attached to the message.
type Document struct {
	Name, MIMEType, Note string
	Text                 string
	Truncated            bool
	Images               []DocumentImage
}

// DocumentImage is a picture from the document, saved as a session asset.
type DocumentImage struct {
	AssetID, Label, Size string
	// Attachment is its position among the attached images (1-based); 0 = not attached.
	Attachment int
	// Seen: the model sees it (attached, or the document is this image).
	Seen bool
}

var documentSummaryTmpl = template.Must(template.New("document-summary.md").Parse(mustRead("document-summary.md")))

// RenderDocumentSummary renders the single message asking the model to read and summarise a document.
func RenderDocumentSummary(d Document) (string, error) {
	var b bytes.Buffer
	if err := documentSummaryTmpl.Execute(&b, d); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

type TopicLine struct {
	ID, Title, Status string
	VizIDs            []string
}

// TopicContext is one topic's research context file (Markdown), already rendered.
type TopicContext struct {
	TopicID string
	File    string
	Recent  bool // a recently researched topic not currently in play (trimmed file)
}

type VizLine struct {
	ID, Kind, Title, TopicID string
	Version                  int
	Placement                string // e.g. "x=40 y=60 640x400, collapsed"; empty if not placed yet
	// Status is "" when the picture is current, else e.g. "generating for 12s" or
	// "failed: generation timed out".
	Status string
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

// SVGGen is the data rendered into svggen.md for F13 Espresso SVG generation.
// Session and topic IDs are intentionally omitted so they stay local.
type SVGGen struct {
	Style       string // "chart" | "diagram" | "card"
	Title       string
	Prompt      string
	DesignBrief string
	Unit        string
	Series      []SVGGenPoint
	Steps       []string
	Findings    []SVGGenFinding
	Width       int
	Height      int
}

// SVGGenPoint is one labelled chart value formatted for the prompt.
type SVGGenPoint struct {
	Label string
	Value string
}

// SVGGenFinding is one condensed research fact (without URLs) for prompt context.
type SVGGenFinding struct {
	Title   string
	Snippet string
}

var svggenTmpl = template.Must(template.New("svggen.md").
	Funcs(template.FuncMap{
		"join": strings.Join,
		"inc":  func(i int) int { return i + 1 },
	}).
	Parse(mustRead("svggen.md")))

// RenderSVGGen renders the single user message for F13 Espresso.
func RenderSVGGen(in SVGGen) (string, error) {
	var b bytes.Buffer
	if err := svggenTmpl.Execute(&b, in); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

func mustRead(name string) string {
	b, err := files.ReadFile(name)
	if err != nil {
		panic("prompts: " + err.Error())
	}
	return string(b)
}
