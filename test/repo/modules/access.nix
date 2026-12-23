# Lets the test scripts in with the public test key of nixpkgs. Everyone knows
# its private half: use this only for machines that nobody else can reach.
{ pkgs, ... }:
let
  keys = import (pkgs.path + "/nixos/tests/ssh-keys.nix") pkgs;
in
{
  users.users.root.openssh.authorizedKeys.keys = [ keys.snakeOilEd25519PublicKey ];
}
