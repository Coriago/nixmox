# A basic NixOS virtual machine.
{ lib, modulesPath, ... }:
{
  imports = [
    (modulesPath + "/profiles/qemu-guest.nix")
    ./vm.nix
    ./access.nix
  ];

  boot.loader.systemd-boot.enable = true;
  boot.loader.efi.canTouchEfiVariables = true;
  boot.loader.timeout = 0;
  boot.kernelParams = [ "console=ttyS0,115200" ];

  networking.useDHCP = lib.mkDefault false;
  networking.useNetworkd = true;
  systemd.network.networks = {
    "20-cluster0" = {
      matchConfig.Name = "cluster0";
      networkConfig.DHCP = lib.mkDefault "ipv4";
      dhcpV4Config.UseGateway = false;
    };
    "20-manage0" = {
      matchConfig.Name = "manage0";
      networkConfig.DHCP = "ipv4";
    };
  };
  # One usable network is enough to start the daemon.
  systemd.network.wait-online.anyInterface = true;

  services.openssh = {
    enable = true;
    settings.PasswordAuthentication = false;
    hostKeys = [
      {
        path = "/etc/ssh/ssh_host_ed25519_key";
        type = "ed25519";
      }
    ];
  };

  nix.settings.experimental-features = [
    "nix-command"
    "flakes"
  ];
  documentation.enable = false;
  system.stateVersion = "26.05";
}
