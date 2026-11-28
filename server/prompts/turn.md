{{/* Per-turn input for the agent loop. Rendered with text/template; see prompts.Turn. */ -}}
## Session context
{{if .Context}}{{.Context}}{{else}}(none — blank canvas){{end}}

## Canvas state
Active topic: {{if .ActiveTopic}}{{.ActiveTopic}}{{else}}(none){{end}}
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
{{end}}
