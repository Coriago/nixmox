{
  self,
  nixpkgs,
  systems,
}:
nixpkgs.lib.genAttrs systems (
  system:
  nixpkgs.lib.genAttrs [ "general" "vm" "pi" ] (
    profile:
    nixpkgs.lib.genAttrs [ "tree" "iso" ] (
      format: import ./system.nix { inherit self nixpkgs; } { inherit system profile format; }
    )
  )
)
