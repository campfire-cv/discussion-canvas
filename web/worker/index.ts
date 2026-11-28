/**
 * The frontend's Cloudflare Worker: it serves the single-page app.
 *
 * Static files are served by the assets router before this runs. What reaches
 * here is a path with no file of its own — a client-side route such as
 * `/c/{sessionId}` — so it answers with the app shell and lets the app read
 * the path. Without this, a reload or a shared canvas link 404s.
 */
export default {
  async fetch(request, env) {
    const url = new URL(request.url);

    // The API and the session WebSocket belong to the Go server, which the
    // Vite dev proxy puts in front of this worker locally (see
    // vite.config.ts). A deployed frontend needs its own route to the server;
    // until then, say so rather than answering with a stub.
    if (url.pathname.startsWith("/api/") || url.pathname.startsWith("/ws/")) {
      return Response.json(
        { error: { code: "not_configured", message: "the API is not routed through the frontend worker" } },
        { status: 501 },
      );
    }

    return env.ASSETS.fetch(new Request(new URL("/", url), request));
  },
} satisfies ExportedHandler<Env>;
