{{/* Per-turn input for the agent loop. Rendered with text/template; see prompts.Turn. */ -}}
## Session context
{{if .Context}}{{.Context}}{{else}}(none — blank canvas){{end}}

## Canvas state
Active topic: {{if .ActiveTopic}}{{.ActiveTopic}}{{else}}(none){{end}}
{{if .Topics}}Topics:
{{range .Topics}}- {{.ID}} "{{.Title}}" ({{.Status}}){{if .VizIDs}} viz: {{join .VizIDs ", "}}{{end}}
{{end}}{{else}}Topics: (none)
{{end}}{{if .Visualizations}}Displayed visualizations:
{{range .Visualizations}}- {{.ID}} [{{.Kind}}] "{{.Title}}" topic={{.TopicID}} v{{.Version}}{{with .Placement}} at {{.}}{{end}}
{{end}}{{else}}Displayed visualizations: (none)
{{end}}User is looking at: {{if .UserFocus}}{{.UserFocus}}{{else}}(nothing in particular){{end}}

## Recent transcript
{{range .Earlier}}{{.}}
{{end}}
## New since your last turn
{{range .New}}{{.}}
{{end}}
