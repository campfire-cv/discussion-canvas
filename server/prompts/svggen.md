{{- if eq .Style "chart" -}}
Draw a horizontal bar chart titled {{.Title}}.{{if .Prompt}} {{.Prompt}}{{end}}
{{- else if eq .Style "diagram" -}}
Draw a flow diagram titled {{.Title}}.{{if .Prompt}} {{.Prompt}}{{end}}
{{- else if .Prompt -}}
{{.Prompt}}
{{- else -}}
{{.Title}}
{{- end -}}
{{- if .DesignBrief}}
Design brief:
{{.DesignBrief}}
{{- end -}}
{{- if and (gt .Width 0) (gt .Height 0)}}
Layout hint: {{.Width}}x{{.Height}} pixels.
{{- else if gt .Width 0}}
Layout hint: width {{.Width}} pixels.
{{- else if gt .Height 0}}
Layout hint: height {{.Height}} pixels.
{{- end -}}
{{- if .Series}}
Use these exact values{{if .Unit}} (unit: {{.Unit}}){{end}}:
{{- range .Series}}
- {{.Label}}: {{.Value}}{{if $.Unit}} {{$.Unit}}{{end}}
{{- end}}
{{- end -}}
{{- if .Steps}}
Include these steps in order:
{{- range $i, $s := .Steps}}
{{inc $i}}. {{$s}}
{{- end}}
{{- end -}}
{{- if .Findings}}
Context from research:
{{- range .Findings}}
- {{.Title}}{{if .Snippet}}: {{.Snippet}}{{end}}
{{- end}}
{{- end -}}
