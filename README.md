# ReasonR distribution

The standard `reasonrd`: the [engine](https://github.com/tycheg/reasonr-engine) with the official plugins — the engine kind [stateless](https://github.com/tycheg/reasonr-stateless), the [PostgreSQL](https://github.com/tycheg/reasonr-postgres), [MongoDB](https://github.com/tycheg/reasonr-mongodb) and [Kafka](https://github.com/tycheg/reasonr-kafka) adapters, the [Vault](https://github.com/tycheg/reasonr-vault) KMS, the [web](https://github.com/tycheg/reasonr-web) bundle and test driver. Nothing requires this module: it requires everything (plan 0022, decision 6).

The official builds (plan 0024) are on the [releases](https://github.com/tycheg/reasonr-dist/releases) — linux/amd64, linux/arm64 (glibc 2.36+) and darwin/arm64, with `SHA256SUMS` — and in the image `ghcr.io/tycheg/reasonrd`. They are built with cgo and `-trimpath` and load binary plugins (`plugins:` in `engine.yaml`, the [engine README](https://github.com/tycheg/reasonr-engine#binary-plugins)):

```bash
v=0.2.0; a=reasonrd_${v}_$(go env GOOS)_$(go env GOARCH).tar.gz
curl -fsSLO https://github.com/tycheg/reasonr-dist/releases/download/v$v/$a
curl -fsSL https://github.com/tycheg/reasonr-dist/releases/download/v$v/SHA256SUMS | grep " $a$" | shasum -a 256 -c -
tar -xzf $a reasonrd
docker pull ghcr.io/tycheg/reasonrd:$v
go install github.com/tycheg/reasonr-dist/cmd/reasonrd@latest   # from source: a plugin for it is built with reasonr-build --host
```

| What | Where |
|---|---|
| The manifest of the official set: the engine, the contract of plugins and the plugins with their versions | `components.yaml` |
| The binary, generated from the manifest (`reasonr-build --main`; `make main`, compared by `make main-check`) | `cmd/reasonrd/main.go` |
| Configuration examples: in memory, PostgreSQL | `engine.example.yaml`, `engine.postgres.yaml` |
| The end-to-end tests of the server: the adapters, the bus, the integration service, personal data, the split by bounded contexts | `e2e/` |
| The tests that need several modules: the adapters on the example models through the engine, the web driver in a browser, a platform's own UI build | `integration/postgres`, `integration/mongodb`, `integration/web` (`testdata/ui`) |

```bash
make check                              # gofmt, vet, staticcheck, main.go against the manifest, the tests
make pg-up mongo-up kafka-up vault-up   # the databases, the bus and the KMS of the tests in Docker
REASONR_TEST_POSTGRES=postgres://reasonr:reasonr@localhost:55432/reasonr \
REASONR_TEST_MONGODB='mongodb://localhost:27018/?directConnection=true' \
REASONR_TEST_KAFKA=localhost:19092 REASONR_TEST_VAULT=http://localhost:18200 make test   # the tests on them run too
reasonrd web install && make ui         # Chromium and the packages of the platform UI build: the browser tests run too
make main                               # regenerate cmd/reasonrd/main.go after a change of components.yaml
make release smoke                      # the official build for this platform, and a binary plugin built for it loads
make image                              # the image of a linux build (on linux)
```

A new version of a plugin is a version in `components.yaml` and `go.mod`; the tests of the distribution run every plugin on the example models.

A release is a tag `vX.Y.Z`: its workflow publishes the official builds to the GitHub release and the image `ghcr.io/tycheg/reasonrd:X.Y.Z` (and `:latest`).
