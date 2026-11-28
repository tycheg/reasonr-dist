GO ?= go
# The standard reasonrd: the manifest (components.yaml) and the binary
# generated from it (cmd/reasonrd/main.go), the end-to-end tests (e2e/) and
# the tests that need several modules (integration/). The tests read the
# example models from the compiler module; the taxi example requires the
# auth module by version: make modules puts it into the module cache. They
# read the models outside this module: -count=1. The tests on PostgreSQL,
# MongoDB, Kafka and Vault run when REASONR_TEST_POSTGRES,
# REASONR_TEST_MONGODB, REASONR_TEST_KAFKA and REASONR_TEST_VAULT are set
# (make pg-up mongo-up kafka-up vault-up; the addresses are in the README);
# the browser tests need Chromium (reasonrd web install) and make ui.
COMPILER = $$($(GO) list -m -f '{{.Dir}}' github.com/tycheg/reasonr-compiler)
UI = integration/web/testdata/ui
# The official build (plan 0024): the archive name, the platform of the Go
# command, the image.
VERSION ?= dev
OS = $$($(GO) env GOOS)
ARCH = $$($(GO) env GOARCH)
IMAGE ?= ghcr.io/tycheg/reasonrd

.PHONY: all check modules main main-check install-check ui fmt-check vet lint test test-race install release smoke image pg-up pg-down mongo-up mongo-down kafka-up kafka-down vault-up vault-down

all: check

check: fmt-check vet lint main-check install-check test

modules:
	$(GO) build -o bin/reasonr github.com/tycheg/reasonr-compiler/cmd/reasonr
	cd "$(COMPILER)/examples/taxi" && $(CURDIR)/bin/reasonr mod download

# cmd/reasonrd/main.go matches the manifest; main regenerates it.
main-check:
	$(GO) run github.com/tycheg/reasonr-engine/cmd/reasonr-build -f components.yaml --main cmd/reasonrd/main.go --check

main:
	$(GO) run github.com/tycheg/reasonr-engine/cmd/reasonr-build -f components.yaml --main cmd/reasonrd/main.go

# go install github.com/tycheg/reasonr-dist/cmd/reasonrd@vX.Y.Z refuses a
# module whose go.mod replaces or excludes modules: versions are pinned by
# requirements.
install-check:
	@if grep -qE '^[[:space:]]*(replace|exclude)\b' go.mod; then echo "go.mod: replace and exclude break go install of reasonrd"; exit 1; fi

# The packages of the platform UI build of TestPlatformUI (from npm).
ui:
	cd $(UI) && npm ci --no-audit --no-fund

fmt-check:
	@out=$$(gofmt -l . | grep -v node_modules); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

vet:
	$(GO) vet ./...

lint:
	staticcheck ./...

test: modules
	$(GO) test -count=1 ./...

test-race: modules
	$(GO) test -race -count=1 ./...

install:
	$(GO) install ./cmd/reasonrd

# The official build of reasonrd for the platform of the Go command: the Go
# of go.mod, -trimpath and cgo — a binary plugin built for it with
# reasonr-build --host loads (plan 0024) — and its archive with the license.
release:
	CGO_ENABLED=1 $(GO) build -trimpath -o bin/reasonrd ./cmd/reasonrd
	tar -czf bin/reasonrd_$(VERSION)_$(OS)_$(ARCH).tar.gz -C bin reasonrd -C .. LICENSE README.md

# The release check: the plugin of smoke/ built for bin/reasonrd loads into it.
smoke:
	$(GO) run github.com/tycheg/reasonr-engine/cmd/reasonr-build -f smoke/plugin.yaml --host bin/reasonrd -o bin/smoke.so
	bin/reasonrd plugin-smoke --plugin bin/smoke.so

# The image of the linux build bin/reasonrd (make release on linux).
image:
	rm -rf bin/image && mkdir -p bin/image/linux-$(ARCH) && cp bin/reasonrd bin/image/linux-$(ARCH)/
	docker build -t $(IMAGE):$(VERSION) -f Dockerfile bin/image

pg-up:
	docker run -d --name reasonr-pg -e POSTGRES_USER=reasonr -e POSTGRES_PASSWORD=reasonr -e POSTGRES_DB=reasonr -p 55432:5432 postgres:19

pg-down:
	docker rm -f reasonr-pg

mongo-up:
	docker run -d --name reasonr-mongo -p 27018:27017 mongo:9.0 --replSet rs0 --bind_ip_all
	until docker exec reasonr-mongo mongosh --quiet --eval 'db.runCommand({ping:1}).ok' >/dev/null 2>&1; do sleep 1; done
	docker exec reasonr-mongo mongosh --quiet --eval 'rs.initiate({_id:"rs0",members:[{_id:0,host:"localhost:27017"}]})'

mongo-down:
	docker rm -f reasonr-mongo

kafka-up:
	docker run -d --name reasonr-kafka -p 19092:9092 \
		-e KAFKA_NODE_ID=1 -e KAFKA_PROCESS_ROLES=broker,controller \
		-e KAFKA_LISTENERS=PLAINTEXT://:9092,CONTROLLER://:9093,INTERNAL://:29092 \
		-e KAFKA_ADVERTISED_LISTENERS=PLAINTEXT://localhost:19092,INTERNAL://localhost:29092 \
		-e KAFKA_CONTROLLER_LISTENER_NAMES=CONTROLLER -e KAFKA_INTER_BROKER_LISTENER_NAME=INTERNAL \
		-e KAFKA_LISTENER_SECURITY_PROTOCOL_MAP=CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT,INTERNAL:PLAINTEXT \
		-e KAFKA_CONTROLLER_QUORUM_VOTERS=1@localhost:9093 \
		-e KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR=1 -e KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR=1 \
		-e KAFKA_TRANSACTION_STATE_LOG_MIN_ISR=1 -e KAFKA_AUTO_CREATE_TOPICS_ENABLE=false \
		apache/kafka:4.4.0
	# The readiness probe runs inside the container: the host listener
	# advertises localhost:19092, which exists only outside, so it uses INTERNAL.
	until docker exec reasonr-kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:29092 --list >/dev/null 2>&1; do sleep 1; done

kafka-down:
	docker rm -f reasonr-kafka

vault-up:
	docker run -d --name reasonr-vault -p 18200:8200 -e VAULT_DEV_ROOT_TOKEN_ID=root -e SKIP_SETCAP=true hashicorp/vault:2.2 server -dev
	until curl -sf http://localhost:18200/v1/sys/health >/dev/null; do sleep 1; done

vault-down:
	docker rm -f reasonr-vault
