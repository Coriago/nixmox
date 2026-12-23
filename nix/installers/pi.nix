# Raspberry Pi 4 and Compute Module 4 (aarch64 only), with the mainline kernel.
{
  config,
  pkgs,
  ...
}:
{
  hardware.enableRedistributableFirmware = true;
  boot.kernelParams = [
    "console=tty1"
    "console=serial0,115200"
  ];
  boot.initrd.availableKernelModules = [
    "nvme"
    "pcie-brcmstb"
    "usbhid"
  ];
  environment.systemPackages = [ pkgs.raspberrypi-eeprom ];
  nixmox.installerFiles = {
    dtbs = "${config.boot.kernelPackages.kernel}/dtbs";
    # Boot firmware for prepare-pi-eeprom, which starts the kernel without U-Boot.
    firmware = pkgs.runCommand "pi-firmware" { } ''
      mkdir -p $out
      cp ${pkgs.raspberrypifw}/share/raspberrypi/boot/{start*.elf,fixup*.dat,bootcode.bin} $out/
      cp ${config.boot.kernelPackages.kernel}/dtbs/broadcom/bcm2711*.dtb $out/
    '';
  };
}
