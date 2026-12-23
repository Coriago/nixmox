# Enables Nixmox on the network that the test machines share.
{
  services.nixmox = {
    enable = true;
    openFirewall = true;
    config = {
      interfaces = [ "cluster0" ];
      git-poll-interval = "10s";
    };
  };
}
