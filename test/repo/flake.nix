{
  description = "GitOps repository of the Nixmox end-to-end tests";

  # The tests always run the Nixmox of the same commit.
  inputs.nixmox.url = "path:../..";
  inputs.nixpkgs.follows = "nixmox/nixpkgs";
  inputs.disko = {
    url = "github:nix-community/disko";
    inputs.nixpkgs.follows = "nixpkgs";
  };

  outputs =
    {
      self,
      nixpkgs,
      nixmox,
      disko,
    }:
    let
      inherit (nixpkgs) lib;
      system = "x86_64-linux";
      # Every directory in hosts/ is a machine, so rendered hosts need no other edit.
      hosts = lib.filterAttrs (_: type: type == "directory") (builtins.readDir ./hosts);
      installer =
        format:
        (nixmox.lib.installer {
          inherit system format;
          profile = "vm";
          modules = [
            ./modules/vm.nix
            ./modules/access.nix
            { services.nixmox.config.interfaces = [ "cluster0" ]; }
          ];
        }).config.system.build;
    in
    {
      nixosModules = {
        base = ./modules/base.nix;
        nixmox = ./modules/nixmox.nix;
        testpkg = ./modules/testpkg.nix;
      };
      nixosConfigurations = lib.mapAttrs (
        name: _:
        lib.nixosSystem {
          inherit system;
          specialArgs = { inherit self; };
          modules = [
            nixmox.nixosModules.default
            disko.nixosModules.disko
            (./hosts + "/${name}/configuration.nix")
            { networking.hostName = lib.mkDefault name; }
            {
              # Flake inputs are part of the image, so guests evaluate offline.
              system.extraDependencies = [
                nixpkgs.outPath
                disko.outPath
              ];
            }
          ];
        }
      ) hosts;
      packages.${system} = {
        installer = (installer "tree").nixmoxInstaller;
        installer-iso = (installer "iso").isoImage;
        # Everything test/scripts needs from Nix.
        test-tools =
          let
            pkgs = nixpkgs.legacyPackages.${system};
            keys = import (nixpkgs + "/nixos/tests/ssh-keys.nix") pkgs;
            image = name: self.nixosConfigurations.${name}.config.system.build.diskoImages;
          in
          pkgs.linkFarm "nixmox-test-tools" {
            nixmox = "${nixmox.packages.${system}.default}/bin/nixmox";
            ssh-key = keys.snakeOilEd25519PrivateKey;
            firmware = pkgs.OVMF.fd.firmware;
            firmware-variables = pkgs.OVMF.fd.variables;
            vm1 = image "vm1";
            unjoined = image "unjoined";
            installer = (installer "iso").isoImage;
          };
      };
    };
}
