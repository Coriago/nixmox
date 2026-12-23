{
  description = "Nixmox cluster lifecycle manager";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      each = nixpkgs.lib.genAttrs systems;
      installers = import ./nix/installers { inherit self nixpkgs systems; };
    in
    {
      packages = each (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          version = "0.1.0-dev";
          vendorHash = "sha256-+/TvgVv7gi691LLsFbiaQD1KXbleIVSoMPoW0uX6Qro=";
        in
        {
          # Boot trees start from kexec, EFI or U-Boot; images go on boot media.
          installer = installers.${system}.general.tree.config.system.build.nixmoxInstaller;
          installer-iso = installers.${system}.general.iso.config.system.build.isoImage;
          installer-vm = installers.${system}.vm.tree.config.system.build.nixmoxInstaller;
          installer-vm-iso = installers.${system}.vm.iso.config.system.build.isoImage;
          default = pkgs.buildGoModule {
            pname = "nixmox";
            inherit version;
            # Fixture/docs changes must not rebuild the daemon deployed by tests.
            src = nixpkgs.lib.fileset.toSource {
              root = ./.;
              fileset = nixpkgs.lib.fileset.unions [
                ./go.mod
                ./go.sum
                ./cmd
                ./internal
              ];
            };
            inherit vendorHash;
            nativeCheckInputs = [ pkgs.gitMinimal ];
            subPackages = [ "cmd/nixmox" ];
            env.CGO_ENABLED = "0";
            ldflags = [
              "-s"
              "-w"
              "-X nixmox/internal/daemon.Version=${version}"
            ];
            postBuild = ''
              mkdir -p ui-assets
              GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o ui-assets/app.wasm ./cmd/nixmox
              cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" ui-assets/wasm_exec.js
            '';
            postInstall = ''
              mkdir -p $out/share/nixmox-ui
              cp ui-assets/* $out/share/nixmox-ui/
            '';
            checkPhase = ''
              runHook preCheck
              # The multi-daemon cluster tests take minutes; `just test` runs them.
              go test ./... -short -count=1 -timeout=120s
              runHook postCheck
            '';
          };
        }
        // nixpkgs.lib.optionalAttrs (system == "aarch64-linux") {
          installer-pi = installers.${system}.pi.tree.config.system.build.nixmoxInstaller;
        }
      );
      devShells = each (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
        in
        {
          default = pkgs.mkShell {
            packages = with pkgs; [
              go
              gopls
              just
              nushell # CLI-driven VM E2E scripts.
              openssh
              nodejs
              python3
              qemu_kvm # VM E2E tests.
              procps # Stop the VMs of a test run.
              util-linux # Detach the VMs of a test run.
              git
              sops
              ssh-to-age
              jq
              greptimedb
              opentelemetry-collector-contrib
              curl
              nixfmt
              ripgrep
            ];
            GOTOOLCHAIN = "local";
            CGO_ENABLED = "0";
          };
        }
      );
      formatter = each (system: nixpkgs.legacyPackages.${system}.nixfmt);
      nixosModules.default = import ./nix/module.nix self;
      # Builds the installer of a profile (general, vm or pi) as a boot tree or an
      # ISO, with extra modules such as SSH keys or network settings.
      lib.installer = import ./nix/installers/system.nix { inherit self nixpkgs; };
    };
}
