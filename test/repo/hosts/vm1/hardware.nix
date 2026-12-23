{
  boot.initrd.availableKernelModules = [
    "ahci"
    "virtio_blk"
    "virtio_pci"
    "virtio_scsi"
    "xhci_pci"
  ];
  nixpkgs.hostPlatform = "x86_64-linux";
}
