.PHONY: all build test fmt lint vet race cover shard-check shard-profiles covergate covergate-base covergate-report vuln tools-test generate generate-check check static clean

# Developer tools are pinned in tools/go.mod and built into bin/tools.
TOOLS := bin/tools
GOLANGCI_LINT := $(TOOLS)/golangci-lint
GOVULNCHECK := $(TOOLS)/govulncheck
COVERGATE := $(TOOLS)/covergate
BUF := $(TOOLS)/buf
PROTOC_GEN_GO := $(TOOLS)/protoc-gen-go
PROTOC_GEN_JSONSCHEMA := $(TOOLS)/protoc-gen-jsonschema
PROTOC_GEN_CONNECT_GO := $(TOOLS)/protoc-gen-connect-go
PROTO_TOOLS := $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_JSONSCHEMA) $(PROTOC_GEN_CONNECT_GO)

# The coverage gate compares against the merge base with COVER_BASE. On a
# GitHub pull request that is the PR's base branch.
COVER_BASE ?= origin/$(or $(GITHUB_BASE_REF),main)
COVER_MIN ?= 80

COVER_OUT ?= cover.out
# A hung CI job dumps its goroutines before the job's 20-minute limit.
COVER_TEST := go test -count=1 -timeout $(if $(GITHUB_ACTIONS),15m,20m) -coverpkg=./... -coverprofile

# CI runs the tests in shards, one runner each. SHARD names one; left empty,
# cover, covergate-base and covergate-report run every test in one go.
#
#   slow  the packages whose tests are slow enough to hold up everything else
#   rest  every other package; add a shard here when one package grows slow
#
# Each shard writes its own profile; the gate merges them (a block is covered
# if any shard covers it) and compares with the same shards at the merge base.
# rest's list is left for the shell, so at the merge base it is that tree's.
SLOW_PKGS := ./internal/duckstore/ ./internal/identityeval/
SHARDS := slow rest
COVER_ARGS_ := ./...
COVER_ARGS_slow := $(SLOW_PKGS)
COVER_ARGS_rest := $$(go list ./... | grep -vxF $(patsubst ./%/,-e bearing.example/%,$(SLOW_PKGS)))
SHARD ?=
COVER_ARGS = $(COVER_ARGS_$(SHARD))
# In CI a missing base or an unmeasurable baseline fails the gate instead of
# skipping it.
COVER_FLAGS ?= $(if $(GITHUB_ACTIONS),-require-base -require-baseline)

all: fmt test build

# check is everything CI runs except the coverage gate, in one process. The
# gate runs only on pull requests (and pushes to main), so a branch with no PR
# is not held to it; `make covergate` tries it locally. CI runs the same steps
# as parallel jobs so a push is answered in the time of the slowest one: static
# (no test run), cover (the tests), race (the packages below under the race
# detector), and on PRs covergate-base (the same tests at the merge base) and
# covergate-report (compares the two profiles). vuln goes last because it
# needs the network (vuln.go.dev).
check: generate-check lint vet tools-test cover race build vuln

# static is check without the test run and the coverage gate.
static: generate-check lint vet tools-test build vuln

build:
	go build -o bin/ ./cmd/...

test:
	go vet ./...
	go test ./...

# The tools module is separate, so ./... does not reach it; lint it with the
# same config from inside it.
fmt: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) fmt ./...
	cd tools && ../$(GOLANGCI_LINT) fmt --config ../.golangci.yml ./...

lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run ./...
	cd tools && ../$(GOLANGCI_LINT) run --config ../.golangci.yml ./...

vet:
	go vet ./...

# The tools module is separate, so ./... above does not reach it.
tools-test:
	go -C tools vet ./...
	go -C tools test ./...

# generate formats and lints proto/ and regenerates gen/go and
# gen/jsonschema (see buf.gen.yaml). Commit the result.
generate: $(PROTO_TOOLS)
	$(BUF) format -w
	$(BUF) lint
	$(BUF) generate
	go generate ./pkg/vocab/

# generate-check fails if proto/ isn't formatted or doesn't lint, or if gen/
# or pkg/vocab/core_gen.go differs from what make generate writes.
generate-check: $(PROTO_TOOLS)
	$(BUF) format --diff --exit-code
	$(BUF) lint
	$(BUF) generate
	go generate ./pkg/vocab/
	@git diff --exit-code -- gen pkg/vocab/core_gen.go || { echo 'gen/ or pkg/vocab/core_gen.go is stale: run make generate and commit the result'; exit 1; }
	@test -z "$$(git status --porcelain --untracked-files=all -- gen)" || \
		{ git status --porcelain --untracked-files=all -- gen; echo 'gen/ has uncommitted files: run make generate and commit the result'; exit 1; }

cover: shard-check
	$(COVER_TEST)=$(COVER_OUT) $(COVER_ARGS)

# shard-check fails if SHARD is not one of SHARDS.
shard-check:
	@[ -z '$(SHARD)' ] || case ' $(SHARDS) ' in *' $(SHARD) '*) ;; *) echo 'SHARD=$(SHARD) is not one of: $(SHARDS)'; exit 1;; esac

# The packages that take locks or run goroutines.
RACE_PKGS ?= ./pkg/server/ ./pkg/server/boot/ ./pkg/store/ ./pkg/adapter/ ./pkg/model/ ./internal/duckstore/ ./internal/fakes/ ./internal/testkit/ ./adapters/openapi/ ./adapters/github/ ./adapters/kubernetes/

# race runs RACE_PKGS under the race detector, which needs cgo and a C
# compiler.
race:
	go test -race -count=1 -timeout $(if $(GITHUB_ACTIONS),10m,20m) $(RACE_PKGS)

# BASE_PROFILE is where covergate-base writes the merge base's coverage and
# covergate-report reads it (COVER_OUT and BASE_PROFILE may be comma-separated
# lists of profiles there, merged). Left empty, covergate-report measures the
# merge base itself, which costs as much as `make cover`.
BASE_PROFILE ?=

# shard-profiles prints the profile of every shard as the gate wants them,
# comma-separated: DIR/PREFIX<shard>.out. CI's check job takes the list from
# here, so a shard that is missing from the workflow's matrix leaves a profile
# missing and fails the gate, instead of dropping its tests unnoticed.
shard-profiles:
	@echo '$(patsubst %,$(DIR)/$(PREFIX)%.out,$(SHARDS))' | tr ' ' ','

covergate: cover covergate-report

covergate-report: $(COVERGATE)
	$(COVERGATE) -profile $(COVER_OUT) -base $(COVER_BASE) -min $(COVER_MIN) $(COVER_FLAGS) \
		$(if $(BASE_PROFILE),-base-profile $(BASE_PROFILE)) -test '$(COVER_TEST)={profile} $(COVER_ARGS)'

# covergate-base runs the tests at the merge base and writes their profile to
# BASE_PROFILE, unless covergate-report would skip the comparison.
covergate-base: shard-check $(COVERGATE)
	test -n '$(BASE_PROFILE)'
	$(COVERGATE) -base $(COVER_BASE) $(COVER_FLAGS) -measure-base $(BASE_PROFILE) -test '$(COVER_TEST)={profile} $(COVER_ARGS)'

# The tools module is separate, and its ./... holds only our own commands;
# "tool" is the pinned tools, whose dependencies its go.mod also picks.
vuln: $(GOVULNCHECK)
	$(GOVULNCHECK) ./...
	$(GOVULNCHECK) -C tools ./... tool

$(GOLANGCI_LINT): tools/go.mod tools/go.sum
	go -C tools build -o ../$(TOOLS)/ github.com/golangci/golangci-lint/v2/cmd/golangci-lint

$(GOVULNCHECK): tools/go.mod tools/go.sum
	go -C tools build -o ../$(TOOLS)/ golang.org/x/vuln/cmd/govulncheck

$(BUF): tools/go.mod tools/go.sum
	go -C tools build -o ../$(TOOLS)/ github.com/bufbuild/buf/cmd/buf

$(PROTOC_GEN_GO): tools/go.mod tools/go.sum
	go -C tools build -o ../$(TOOLS)/ google.golang.org/protobuf/cmd/protoc-gen-go

$(PROTOC_GEN_JSONSCHEMA): tools/go.mod tools/go.sum
	go -C tools build -o ../$(TOOLS)/ github.com/bufbuild/protoschema-plugins/cmd/protoc-gen-jsonschema

$(PROTOC_GEN_CONNECT_GO): tools/go.mod tools/go.sum
	go -C tools build -o ../$(TOOLS)/ connectrpc.com/connect/cmd/protoc-gen-connect-go

$(COVERGATE): tools/go.mod $(wildcard tools/covergate/*.go)
	go -C tools build -o ../$(TOOLS)/ ./covergate

clean:
	rm -rf bin cover.out
