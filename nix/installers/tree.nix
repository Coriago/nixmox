# Files any install-prepare method can boot: kernel, initrd, cmdline, and for
# ARM boards dtbs and firmware. The whole system runs from memory.
{
  config,
  lib,
  pkgs,
  modulesPath,
  ...
}:
{
  imports = [ (modulesPath + "/installer/netboot/netboot.nix") ];
  config.netboot.squashfsCompression = "zstd -Xcompression-level 6";

  options.nixmox.installerFiles = lib.mkOption {
    type = lib.types.attrsOf lib.types.path;
    default = { };
    description = "More files of the boot tree, by name.";
  };

  config.system.build.nixmoxInstaller = pkgs.linkFarm "nixmox-installer" (
    {
      kernel = "${config.system.build.kernel}/${config.system.boot.loader.kernelFile}";
      initrd = "${config.system.build.netbootRamdisk}/initrd";
      cmdline = pkgs.writeText "cmdline" "init=${config.system.build.toplevel}/init ${toString config.boot.kernelParams}";
    }
    // config.nixmox.installerFiles
  );

  # Preserved identity arrives in an archive appended to the initrd. Put it in
  # place before the installer's own services look for state and host keys.
  config.boot.initrd.systemd.services.nixmox-handoff = {
    description = "Restore the identity of this node";
    wantedBy = [ "initrd.target" ];
    after = [ "initrd-fs.target" ];
    before = [
      "initrd.target"
      "initrd-nixos-activation.service"
    ];
    unitConfig = {
      DefaultDependencies = false;
      ConditionPathExists = "/nixmox-handoff";
      RequiresMountsFor = "/sysroot";
    };
    serviceConfig.Type = "oneshot";
    script = "cp -a /nixmox-handoff/. /sysroot/";
  };
  config.assertions = [
    {
      assertion = config.boot.initrd.systemd.enable;
      message = "The Nixmox installer needs boot.initrd.systemd.enable to receive the node identity.";
    }
  ];
}
