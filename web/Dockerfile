# syntax=docker/dockerfile:1

# Dev image for the canvas frontend: the Vite dev server, with HMR.
#
# docker-compose bind-mounts ./web over /app and keeps /app/node_modules as an
# anonymous volume, so edits on the host reload live while the dependencies
# stay the ones installed in here — the host's are built for the host's OS and
# CPU (esbuild, rollup and workerd all ship native binaries). The COPY below
# is what makes the image runnable on its own, without the mount.
#
# Debian rather than Alpine because some of the toolchain's native binaries
# (wrangler's workerd among them) are built against glibc and will not start on
# musl. Alpine would work once those devDependencies are gone.
#
# No secrets belong in here. The browser only ever talks to /api and /ws, which
# Vite proxies to the Go server (VITE_PROXY_TARGET, http://server:8080 in
# compose).
FROM node:26-bookworm-slim

WORKDIR /app

# Dependencies first, so editing source does not reinstall them. `npm ci`
# needs the lockfile to match package.json; the fallback keeps the image
# building while someone is mid-change on dependencies.
COPY package.json package-lock.json* ./
RUN npm ci || npm install

COPY . .

# Vite's default port. --host binds 0.0.0.0 instead of localhost, without
# which the dev server is unreachable from outside the container and the
# compose port mapping would just hang.
EXPOSE 5173
CMD ["npm", "run", "dev", "--", "--host", "0.0.0.0", "--port", "5173"]
