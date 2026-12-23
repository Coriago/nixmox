# First member of the test cluster. It also gives addresses to the others.
{ self, ... }:
{
  imports = [
    self.nixosModules.base
    self.nixosModules.nixmox
    ./hardware.nix
    ./disk.nix
  ];

  systemd.network.networks."20-cluster0" = {
    address = [ "192.168.50.1/24" ];
    networkConfig = {
      DHCP = "no";
      DHCPServer = true;
    };
    dhcpServerConfig = {
      PoolOffset = 10;
      PoolSize = 50;
      EmitDNS = false;
      EmitRouter = false;
      DefaultLeaseTimeSec = "12h";
    };
  };
  networking.firewall.interfaces.cluster0.allowedUDPPorts = [ 67 ];
}
