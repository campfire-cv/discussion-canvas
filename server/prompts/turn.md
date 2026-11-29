{{/* Per-turn input for the agent loop. Rendered with text/template; see prompts.Turn. */ -}}
{{with .Document}}## Document dropped on the canvas
A participant just dropped "{{.Name}}" ({{.MIMEType}}) onto the canvas to discuss it.{{if .Note}}
Their note: {{.Note}}{{end}}
This turn is for that document: read it and open the discussion with **2 to 8 slides** — follow
"Documents dropped on the canvas" in your instructions.
{{if .Text}}
<document name="{{.Name}}">
{{.Text}}
</document>{{if .Truncated}}
(The document was longer; the rest was cut off.){{end}}
{{else}}
The document is attached to this message.
{{end}}{{if .Images}}
Pictures from the document, saved as session assets{{if .Text}} (attached to this message in this order){{else}} (attached after the document, in this order){{end}}:
{{range .Images}}- {{.AssetID}}{{with .Label}} — {{.}}{{end}}{{with .Size}}, {{.}} px{{end}}{{if .Attachment}} (attached image {{.Attachment}}){{else if .Seen}} (the dropped image itself){{else}} (not attached separately){{end}}
{{end}}{{end}}
{{end}}## Session context
{{if .Context}}{{.Context}}{{else}}(none — blank canvas){{end}}

## Canvas state
Active topic: {{if .ActiveTopic}}{{.ActiveTopic}}{{else}}(none) — name one now if the lines below say what the conversation is about (see "Name the topic early"){{end}}
{{if .Topics}}Topics:
{{range .Topics}}- {{.ID}} "{{.Title}}" ({{.Status}}){{if .VizIDs}} viz: {{join .VizIDs ", "}}{{end}}
{{end}}{{else}}Topics: (none)
{{end}}{{if .Visualizations}}Displayed visualizations:
{{range .Visualizations}}- {{.ID}} [{{.Kind}}] "{{.Title}}" topic={{.TopicID}} v{{.Version}}{{with .Placement}} at {{.}}{{end}}{{with .Status}} — {{.}}{{end}}
{{end}}{{else}}Displayed visualizations: (none)
{{end}}User is looking at: {{if .UserFocus}}{{.UserFocus}}{{else}}(nothing in particular){{end}}

## Research context
{{if .Research}}Everything already researched for the topics in play, plus trimmed files (`recent="true"`) for
other recently researched topics. Use it before calling `research`; full files for any topic:
`get_topic_context`.
{{range .Research}}
<context_file topic="{{.TopicID}}"{{if .Recent}} recent="true"{{end}}>
{{.File}}
</context_file>
{{end}}{{else}}(no topic in play yet)
{{end}}
## Conversation so far
The whole discussion with `[mm:ss]` timestamps. `>> canvas:` lines mark where you created, changed
or removed a visualization, in the order it happened.
{{range .Earlier}}{{.}}
{{end}}
## New since your last turn
{{range .New}}{{.}}
{{end}}{{if .StillSpeaking}}
## Still speaking (unfinished)
Someone is mid-sentence right now: "{{.StillSpeaking}}…"
{{if .ActOnUnfinished}}Don't wait for the rest of the sentence: act on what is already clear — research it and create
or change visualizations now, the same as for a finished line. When the finished sentence arrives
next turn, build on what you made (update it) rather than starting it again.
{{else}}The thought isn't finished: research what it's about (pass `topic` with a title to start the
topic), but don't create, draw or change anything on the canvas yet — the finished sentence comes in
your next turn, and that's where you build on this research.
{{end}}{{end}}
