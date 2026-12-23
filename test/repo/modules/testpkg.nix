# A package that shows whether a deployment took effect.
{ pkgs, ... }:
{
  environment.systemPackages = [ (pkgs.writeShellScriptBin "nixmox-testpkg" "echo deployed by nixmox") ];
}
