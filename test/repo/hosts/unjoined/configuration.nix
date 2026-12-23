# A normally installed machine that is in no cluster yet. It becomes vm3.
{ self, ... }:
{
  imports = [
    self.nixosModules.base
    self.nixosModules.nixmox
    ../vm1/hardware.nix
    ../vm1/disk.nix
  ];
  networking.hostName = "vm3";
}
