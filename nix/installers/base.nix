# What every installer has: the daemon in installer mode, the terminal interface
# on the console, and tools for the disks people commonly choose.
{
  config,
  lib,
  pkgs,
  modulesPath,
  ...
}:
{
  imports = [
    (modulesPath + "/profiles/minimal.nix")
    (modulesPath + "/profiles/installation-device.nix")
  ];

  services.nixmox = {
    enable = true;
    # Hosts of the cluster reach the installer to enroll it and to copy systems.
    openFirewall = true;
    config.environment = "installer";
  };

  # The interface sets up Wi-Fi through NetworkManager.
  networking.networkmanager.enable = lib.mkDefault true;

  services.openssh = {
    enable = true;
    hostKeys = [
      {
        path = "/etc/ssh/ssh_host_ed25519_key";
        type = "ed25519";
      }
    ];
    settings = {
      PasswordAuthentication = false;
      KbdInteractiveAuthentication = false;
      PermitRootLogin = "prohibit-password";
    };
  };

  nix.settings.experimental-features = [
    "nix-command"
    "flakes"
  ];
  environment.systemPackages = with pkgs; [
    parted
    gptfdisk
    dosfstools
    e2fsprogs
    btrfs-progs
    xfsprogs
  ];
  # The writable store lives in memory; let it use most of it.
  fileSystems."/nix/.rw-store".options = [ "size=80%" ];
  # Installing must not be interrupted by an idle laptop.
  systemd.targets = lib.genAttrs [ "sleep" "suspend" "hibernate" ] (_: {
    enable = false;
  });

  services.getty = {
    helpLine = lib.mkForce "Nixmox installer";
    loginProgram = pkgs.writeShellScript "nixmox-installer-console" ''
      exec ${lib.getExe' config.services.nixmox.package "nixmox"} ui
    '';
  };
  system.stateVersion = lib.mkDefault lib.trivial.release;
}
