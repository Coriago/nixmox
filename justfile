# Run through direnv, or with: nix develop -c just <recipe>

# Everything, including the multi-daemon cluster tests (about a minute).
test:
    go test ./... -count=1 -timeout=300s

# Without the cluster tests. The package build runs these too.
test-short:
    go test -short ./... -count=1

test-race:
    CGO_ENABLED=1 go test -race ./... -count=1 -timeout=600s

# Joining, promotion, demotion, removal, cold restart and recovery.
test-cluster:
    go test ./internal/app -count=1 -v -timeout=300s

check:
    test -z "$(gofmt -l cmd internal)"
    go vet ./...
    GOOS=js GOARCH=wasm go vet ./cmd/nixmox

build: ui-assets
    go build -o bin/nixmox ./cmd/nixmox

# The browser interface. Serve it with: nixmox daemon --ui-assets ui-assets
ui-assets:
    mkdir -p ui-assets
    GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o ui-assets/app.wasm ./cmd/nixmox
    install -m644 "$(go env GOROOT)/lib/wasm/wasm_exec.js" ui-assets/wasm_exec.js

run *args:
    go run ./cmd/nixmox {{args}}

build-package:
    nix build .#default --no-link --print-out-paths

# installer, installer-iso, installer-vm, installer-vm-iso, or installer-pi on aarch64.
build-installer package="installer-iso":
    nix build ".#{{package}}" --out-link result

# Evaluate the packages of every system without building them.
check-packages:
    nix eval --json .#packages --apply 'builtins.mapAttrs (_: builtins.mapAttrs (_: p: p.drvPath))'

# The test plan in virtual machines. Options: --local (use this working tree instead of
# GitHub), --from N, --through N, --keep (leave the machines running).
[positional-arguments]
e2e *args:
    nu test/scripts/run.nu "$@"

e2e-stop:
    nu test/scripts/run.nu stop
