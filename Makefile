BINARY   = zuano
VERSION := $(shell git describe --tags --always --dirty)
GIT_SHA := $(shell git rev-parse --short HEAD)
DATE    := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# Not named GOFLAGS: with one in the environment make exports this value, and `go test` rejects the linker flags.
BUILDFLAGS = -trimpath -ldflags "-s -w -X main.version=$(VERSION) -X main.commit=$(GIT_SHA) -X main.date=$(DATE)"

build:
	go build $(BUILDFLAGS) -o $(BINARY) ./cmd/zuano

install: build
	mkdir -p ~/.local/bin
	cp $(BINARY) ~/.local/bin/$(BINARY)
	@echo "Installed to ~/.local/bin/$(BINARY)"

test:
	go test -race ./...

vet:
	go vet ./...

clean:
	rm -f $(BINARY)

# Copies the policy JSON Schema from a gateway release into the CLI:
# make gen-policy-schema GATEWAY_SCHEMA=/path/to/public/schemas/policy/v1.json
# Rewrites the list of gateway routes the route test reads. GATEWAY is the
# gateway checkout (the directory with app/); `make gateway-routes-check
# GATEWAY=...` fails when the list is out of date.
gateway-routes:
	go run ./scripts/gateway-routes -gateway "$(GATEWAY)"

gateway-routes-check:
	go run ./scripts/gateway-routes -gateway "$(GATEWAY)" -check

gen-policy-schema:
	@test -n "$(GATEWAY_SCHEMA)" || { echo "set GATEWAY_SCHEMA to the gateway's policy/v1.json" >&2; exit 2; }
	cp "$(GATEWAY_SCHEMA)" internal/policyfile/schema/policy-v1.json

# Copies the evaluation config schema from a gateway release and pins its hash:
# make gen-evals-schema GATEWAY_EVALS_SCHEMA=/path/to/public/schemas/evals/v1.json
gen-evals-schema:
	@test -n "$(GATEWAY_EVALS_SCHEMA)" || { echo "set GATEWAY_EVALS_SCHEMA to the gateway's evals/v1.json" >&2; exit 2; }
	cp "$(GATEWAY_EVALS_SCHEMA)" internal/evals/schema/evals-v1.json
	python3 -c "import hashlib,sys; sys.stdout.write(hashlib.sha256(open('internal/evals/schema/evals-v1.json','rb').read()).hexdigest())" > internal/evals/schema/evals-v1.sha256

# Copies the grader and statistics conformance vectors from a gateway release
# and records their hashes, which the tests check:
# make gen-evals-fixtures GATEWAY_EVALS_FIXTURES=/path/to/lib/evals/__fixtures__
gen-evals-fixtures:
	@test -n "$(GATEWAY_EVALS_FIXTURES)" || { echo "set GATEWAY_EVALS_FIXTURES to the gateway's evals fixture directory" >&2; exit 2; }
	cp "$(GATEWAY_EVALS_FIXTURES)/stats.json" "$(GATEWAY_EVALS_FIXTURES)/graders.json" internal/evals/testdata/conformance/
	cd internal/evals/testdata/conformance && (sha256sum assertions.json graders.json stats.json || shasum -a 256 assertions.json graders.json stats.json) > SHA256SUMS

# Copies the assertion vectors the gateway's graders and this client share:
# make gen-evals-assertions GATEWAY_ASSERTIONS=/path/to/lib/evals/graders/__fixtures__/assertions.json
gen-evals-assertions:
	@test -n "$(GATEWAY_ASSERTIONS)" || { echo "set GATEWAY_ASSERTIONS to the gateway's assertions.json" >&2; exit 2; }
	cp "$(GATEWAY_ASSERTIONS)" internal/evals/testdata/conformance/assertions.json
	cd internal/evals/testdata/conformance && (sha256sum assertions.json graders.json stats.json || shasum -a 256 assertions.json graders.json stats.json) > SHA256SUMS

# Copies the site path vectors the gateway's rules and this client share:
# make gen-artifact-paths GATEWAY_ARTIFACT_PATHS=/path/to/__tests__/fixtures/artifact-paths.json
gen-artifact-paths:
	@test -n "$(GATEWAY_ARTIFACT_PATHS)" || { echo "set GATEWAY_ARTIFACT_PATHS to the gateway's artifact-paths.json" >&2; exit 2; }
	cp "$(GATEWAY_ARTIFACT_PATHS)" internal/drop/testdata/paths.json

# Copies the gateway's OpenAPI document the contract tests read:
# make gen-openapi GATEWAY_OPENAPI=/path/to/gateway/openapi/v1.json
gen-openapi:
	@test -n "$(GATEWAY_OPENAPI)" || { echo "set GATEWAY_OPENAPI to the gateway's openapi/v1.json" >&2; exit 2; }
	cp "$(GATEWAY_OPENAPI)" internal/cli/testdata/contracts/openapi-v1.json

# Copies the frame and seal vectors the gateway, the broker and the connector agent share:
# make gen-network-vectors GATEWAY_PROTOCOL=/path/to/gateway/lib/networks/protocol
gen-network-vectors:
	@test -n "$(GATEWAY_PROTOCOL)" || { echo "set GATEWAY_PROTOCOL to the gateway's lib/networks/protocol directory" >&2; exit 2; }
	cp "$(GATEWAY_PROTOCOL)/frames.vectors.json" internal/tunnel/testdata/frames.json
	cp "$(GATEWAY_PROTOCOL)/seal.vectors.json" internal/tunnel/testdata/seal.json

.PHONY: build install test vet clean gen-policy-schema gen-evals-schema gen-evals-fixtures gen-evals-assertions gen-artifact-paths gen-openapi gen-network-vectors gateway-routes gateway-routes-check
