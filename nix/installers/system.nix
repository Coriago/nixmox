# One installer system: a hardware profile in a boot format.
{ self, nixpkgs }:
{
  system,
  profile ? "general",
  format ? "tree",
  modules ? [ ],
}:
nixpkgs.lib.nixosSystem {
  inherit system;
  modules = [
    self.nixosModules.default
    ./base.nix
    (./. + "/${profile}.nix")
    (./. + "/${format}.nix")
    { networking.hostName = nixpkgs.lib.mkDefault "nixmox-installer"; }
  ]
  ++ modules;
}
