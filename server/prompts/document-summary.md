{{/* Reads a document the user dropped on the canvas and summarises it. Rendered with text/template; data = prompts.Document. */ -}}
A participant in a live, spoken discussion dropped a document onto the shared canvas so the group
can discuss it. Read it and write the summary the discussion agent will keep for the rest of the
session (the document itself is not kept, so anything left out is lost).

Write Markdown, at most about 400 words:
- First line: what the document is (kind, subject, author or date if stated), in one sentence.
- `Key points:` the 3–8 points that matter most for a discussion, each one line.
- `Figures:` every number, date, price, name or quantity worth showing on a slide, with its unit
  and what it measures, exactly as the document states it. Omit the section if there are none.
- `Open questions:` decisions, disagreements or action items it raises, if any.
- `Pictures:` when pictures are listed below, one line per picture you can see: its asset id, then
  what it shows (a chart of what, a diagram of what, a photo of what, a logo) and whether it would
  make a good slide on its own. Skip decorative ones (logos, dividers) with "decorative".

Stick to what the document says; never add facts. Write in the document's language.

Document: "{{.Name}}" ({{.MIMEType}}){{if .Note}}
Note from the person who dropped it: {{.Note}}{{end}}
{{if .Text}}
<document>
{{.Text}}
</document>{{if .Truncated}}
(The document was longer; the rest was cut off.){{end}}
{{else}}
The document is attached to this message.
{{end}}
{{if .Images}}
Pictures from the document, saved as session assets{{if .Text}} (attached to this message in this order){{else}} (attached after the document, in this order){{end}}:
{{range .Images}}- {{.AssetID}}{{with .Label}} — {{.}}{{end}}{{with .Size}}, {{.}} px{{end}}{{if .Attachment}} (attached image {{.Attachment}}){{else if .Seen}} (the dropped image itself){{else}} (not attached separately){{end}}
{{end}}{{end}}
