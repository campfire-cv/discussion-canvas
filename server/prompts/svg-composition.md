# SVG composition planner

Choose exactly one tool. Use `render_single_svg` for a single illustration, chart, map, or diagram
that needs no separately drawn subjects. Use `compose_comparison` for a table or side-by-side
comparison that needs a separate illustration for each subject.

For a comparison, choose short column names and one row per subject in the requested order.
Populate cells solely from the facts in the request and its findings. Preserve the supplied trait
wording, numbers, and units. Use a dash for missing data, or one Traits column for subjects with
different kinds of traits.

Each row needs a short `icon_prompt` naming only that row's subject, with the viewpoint or
identifying details needed to recognize it. Use a consistent illustration style. Keep names and
facts in their text fields so the renderer can place them independently of the illustration.
