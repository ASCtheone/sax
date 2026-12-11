# sax engine

The sax container engine (roadmap phase 0.4 onward): a **Docker Engine API** server on top of **containerd**. It's its own Go module, `github.com/asc/sax/engine`, so the containerd client and moby's API types stay out of the `sax` CLI.

- `api/` is the HTTP API. Types come from `github.com/moby/moby/api` (API **1.57**, minimum **1.44**, like Docker Engine 29). Versioned paths are `/v1.NN/...`, and errors use Docker's `{"message": ...}` body. Any endpoint not implemented yet answers 404 with `not implemented by sax yet`.
- `containerd/` is the backend, using containerd's v2 client. Everything sax owns lives in one namespace (`sax`).
- `host/` holds kernel, OS, CPU and memory facts for `/info`.
- `cmd/sax-engine` is the daemon: `--listen /run/sax/engine.sock --containerd /run/containerd/containerd.sock --namespace sax --root /var/lib/sax/engine`.

Served today: `GET|HEAD /_ping`, `GET /version`, `GET /info`.

**Where it runs:**
- **Mac:** in the container machine. sax-init starts it after containerd and buildkitd, and `sax-machine` forwards its socket to `~/.sax/machines/<name>/docker.sock`:
  ```
  sax cm machine start
  DOCKER_HOST=unix://$HOME/.sax/machines/default/docker.sock docker version   # Server: sax engine
  ```
- **Linux:** natively, as the `sax-engine` and `sax-buildkitd` systemd services on the system containerd (`packaging/linux`: tarball with `install.sh`, deb and rpm). `sax cm machine status` shows it; `DOCKER_HOST=unix:///run/sax/engine.sock` for the docker CLI.

**Tests:**
- `go test -race ./...`
- `go test -tags integration ./containerd`, which needs a containerd (`SAX_CONTAINERD_ADDRESS`, root).
