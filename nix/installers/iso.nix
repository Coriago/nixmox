# Bootable image for USB drives, SD cards and virtual machines.
{ pkgs, modulesPath, ... }:
{
  imports = [ (modulesPath + "/installer/cd-dvd/iso-image.nix") ];
  isoImage = {
    makeEfiBootable = true;
    makeBiosBootable = pkgs.stdenv.hostPlatform.isx86_64;
    makeUsbBootable = true;
    squashfsCompression = "zstd -Xcompression-level 6";
  };
}
