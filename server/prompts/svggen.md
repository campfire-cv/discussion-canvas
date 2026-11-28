{{- if eq .Style "chart" -}}
Draw a clean horizontal bar chart titled {{.Title}}.
{{- else if eq .Style "diagram" -}}
Draw a clean flow diagram titled {{.Title}}.
{{- else -}}
Draw a compact illustration titled {{.Title}}.
{{- end -}}
{{- if .Prompt}}
Subject and takeaway: {{.Prompt}}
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
{{- end}}
{{if or (eq .Style "chart") (eq .Style "diagram")}}
Honor the supplied design direction, labels, values, units, and step order. Pair short labels with
meaningful marks. Keep text, marks, and connectors readable and inside the viewBox. Use research
to support the main takeaway.
{{else}}
Draw one recognizable subject using the requested view and distinctive details.
{{end -}}

Return one complete, self-contained SVG with a viewBox and no scripts or external references.
