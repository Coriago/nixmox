# Virtual hardware shared by installed systems and the installer.
{
  # test/scripts/lib/vm.nu puts the two network cards into these slots.
  systemd.network.links = {
    "10-cluster0" = {
      matchConfig.Path = "pci-0000:00:05.0";
      linkConfig.Name = "cluster0"; # shared by all machines
    };
    "10-manage0" = {
      matchConfig.Path = "pci-0000:00:06.0";
      linkConfig.Name = "manage0"; # internet, and the tests' way in
    };
  };
}
