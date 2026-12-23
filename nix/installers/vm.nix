# Virtual machines with virtio devices and a serial console.
{
  lib,
  pkgs,
  modulesPath,
  ...
}:
{
  imports = [ (modulesPath + "/profiles/qemu-guest.nix") ];

  services.qemuGuest.enable = true;
  boot.kernelParams = [
    "console=tty0"
    (if pkgs.stdenv.hostPlatform.isx86_64 then "console=ttyS0,115200" else "console=ttyAMA0,115200")
  ];
  hardware.enableRedistributableFirmware = lib.mkForce false;
}
