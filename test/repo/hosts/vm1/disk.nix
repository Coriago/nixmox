{
  imports = [ (import ../../modules/disk.nix { device = "/dev/vda"; }) ];
  # The tests start this machine from an image.
  disko.imageBuilder.imageFormat = "qcow2";
}
