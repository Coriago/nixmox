self:
{
  config,
  lib,
  options,
  pkgs,
  ...
}:
let
  inherit (lib) mkOption types;
  cfg = config.services.nixmox;
  daemon = cfg.config;
  # Empty values mean "use the daemon's default".
  configFile = (pkgs.formats.json { }).generate "nixmox.json" (
    lib.filterAttrs (_: v: v != null && v != "") daemon
  );
  port =
    default: description:
    mkOption {
      type = types.port;
      inherit default description;
    };
  strings =
    default: description:
    mkOption {
      type = types.listOf types.str;
      inherit default description;
    };
  listenPort = lib.toInt (lib.last (lib.splitString ":" daemon.listen));
in
{
  options.services.nixmox = {
    enable = lib.mkEnableOption "the Nixmox host-management daemon";
    package = mkOption {
      type = types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
      defaultText = lib.literalExpression "nixmox.packages.\${pkgs.stdenv.hostPlatform.system}.default";
      description = "Nixmox package providing bin/nixmox.";
    };
    openFirewall = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Open the API, NATS and discovery ports on every interface. The API has no
        login: only do this on networks where every device may manage this host.
      '';
    };
    cachePublicKeys = mkOption {
      type = types.listOf types.str;
      default = [ ];
      example = [ "nixmox-0123456789abcdef:..." ];
      description = ''
        Cluster cache keys (`nixmox cache show`) that every Nix command on this host
        trusts. Nixmox passes the cache to its own builds without this.
      '';
    };
    environmentFile = mkOption {
      type = types.nullOr types.path;
      default = null;
      description = "Runtime file with NIXMOX_* variables, for values that must not enter the Nix store, such as NIXMOX_CLUSTER_SEED.";
    };
    config = mkOption {
      default = { };
      description = ''
        Daemon configuration. Keys match the flags of `nixmox daemon`. This ends up
        in the public Nix store; use environmentFile for secrets.
      '';
      type = types.submodule {
        options = {
          environment = mkOption {
            type = types.enum [
              "installed"
              "installer"
            ];
            default = "installed";
            description = "Kind of system the daemon runs in.";
          };
          name = mkOption {
            type = types.str;
            default = "";
            description = "Node name; empty uses the hostname.";
          };
          state-dir = mkOption {
            type = types.strMatching "/.+";
            default = "/var/lib/nixmox";
            description = "Private persistent state.";
          };
          listen = mkOption {
            type = types.strMatching ".*:[0-9]+";
            default = "0.0.0.0:8080";
            description = "HTTP listen address of the API and the browser interface.";
          };
          interfaces = strings [ ] "Interfaces to publish to other hosts, as patterns. Empty publishes all.";
          overlay-interfaces = strings [
            "tailscale*"
            "wg*"
            "zt*"
            "nebula*"
            "netbird*"
          ] "Interfaces of overlay networks, which are preferred over the LAN.";
          advertise = strings [ ] "Addresses to publish instead of the detected ones.";
          nats-host = mkOption {
            type = types.str;
            default = "0.0.0.0";
            description = "Listen address of the embedded NATS servers.";
          };
          nats-port = port 4222 "NATS client port.";
          route-port = port 6222 "NATS route port.";
          bootstrap-port = port 4223 "Bootstrap NATS client port.";
          bootstrap-route-port = port 6223 "Bootstrap NATS route port.";
          discovery-port = mkOption {
            type = types.ints.between 0 65535;
            default = 47890;
            description = "UDP port of LAN discovery; zero disables it.";
          };
          ssh-host-key = mkOption {
            type = types.strMatching "/.+";
            default = "/etc/ssh/ssh_host_ed25519_key";
            description = "SSH host key that identifies this host and derives its age key.";
          };
          git-poll-interval = mkOption {
            type = types.str;
            default = "1m";
            description = "How often tracked repositories are fetched.";
          };
          ui-assets = mkOption {
            type = types.str;
            default = "";
            description = "Directory with the browser interface; empty uses the packaged one.";
          };
          log-level = mkOption {
            type = types.enum [
              "debug"
              "info"
              "warn"
              "error"
            ];
            default = "info";
            description = "Lowest level that is logged.";
          };
        };
      };
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = lib.allUnique (
          with daemon;
          [
            listenPort
            nats-port
            route-port
            bootstrap-port
            bootstrap-route-port
          ]
        );
        message = "services.nixmox.config: HTTP, NATS and bootstrap ports must be distinct.";
      }
    ];
    environment.systemPackages = [ cfg.package ];
    networking.firewall = lib.mkIf cfg.openFirewall {
      allowedTCPPorts = [
        listenPort
        daemon.nats-port
        daemon.route-port
        daemon.bootstrap-port
        daemon.bootstrap-route-port
      ];
      allowedUDPPorts = lib.optional (daemon.discovery-port != 0) daemon.discovery-port;
    };
    nix.settings = lib.mkIf (cfg.cachePublicKeys != [ ]) {
      extra-substituters = [ "http://127.0.0.1:${toString listenPort}/cache" ];
      extra-trusted-public-keys = cfg.cachePublicKeys;
    };

    systemd.services.nixmox = {
      description = "Nixmox host-management daemon";
      # A deployment must not stop the daemon that runs it. New versions start with
      # `nixmox host restart-daemon` or a reboot.
      restartIfChanged = false;
      stopIfChanged = false;
      wantedBy = [ "multi-user.target" ];
      wants = [
        "network-online.target"
        "sshd-keygen.service"
      ];
      after = [
        "network-online.target"
        "sshd-keygen.service"
      ];
      path = [
        config.nix.package
        pkgs.bash
        pkgs.dosfstools
        pkgs.efibootmgr
        pkgs.gh
        pkgs.git
        pkgs.kexec-tools
        pkgs.nixos-install-tools
        pkgs.openssh
        pkgs.sops
        pkgs.util-linux
      ]
      ++ lib.optional config.networking.networkmanager.enable pkgs.networkmanager
      ++ lib.optional pkgs.stdenv.hostPlatform.isAarch64 pkgs.raspberrypi-eeprom;
      serviceConfig = {
        ExecStart = "${lib.getExe' cfg.package "nixmox"} daemon --config ${configFile}";
        # Installing and activating systems needs root, and files it creates in an
        # installed system need normal permissions. Private state sets its own.
        User = "root";
        UMask = "0022";
        Restart = "always";
        RestartSec = 2;
        TimeoutStopSec = 30;
        EnvironmentFile = lib.mkIf (cfg.environmentFile != null) cfg.environmentFile;
      }
      // lib.optionalAttrs (daemon.state-dir == "/var/lib/nixmox") {
        StateDirectory = "nixmox";
        StateDirectoryMode = "0700";
      };
    };
    systemd.tmpfiles.settings.nixmox = lib.mkIf (daemon.state-dir != "/var/lib/nixmox") {
      ${daemon.state-dir}.d = {
        mode = "0700";
        user = "root";
        group = "root";
      };
    };

    # What a fresh deployment must know before it formats anything.
    system.build.nixmoxInstall = pkgs.writeText "nixmox-install.json" (
      builtins.toJSON {
        system = pkgs.stdenv.hostPlatform.system;
        disko = lib.optionalString (options ? disko) "${config.system.build.diskoScript}";
        disks = lib.optionals (options ? disko) (
          lib.mapAttrsToList (_: d: d.device) config.disko.devices.disk
        );
        efi =
          config.boot.loader.systemd-boot.enable
          || (config.boot.loader.grub.enable && config.boot.loader.grub.efiSupport);
        extlinux = config.boot.loader.generic-extlinux-compatible.enable;
        piFirmware = config.boot.loader ? raspberry-pi && config.boot.loader.raspberry-pi.enable or false;
        stateDir = daemon.state-dir;
        sshHostKey = daemon.ssh-host-key;
      }
    );
  };
}
