#!/usr/bin/env nu
# Runs the end-to-end tests of test/plan.md in virtual machines.
#
#   nu test/scripts/run.nu                  all phases, from GitHub
#   nu test/scripts/run.nu --local          all phases, from the working tree
#   nu test/scripts/run.nu --from 3 --keep  continue with machines of an earlier run

use lib/repo.nu
use lib/report.nu *
use lib/vm.nu *
use phase1.nu
use phase2.nu
use phase3.nu
use phase4.nu

const runs = path self ../runs

def main [
  --from: int = 1      # first phase; later ones need the machines of a kept run
  --through: int = 4   # last phase
  --local              # use the working tree instead of GitHub
  --keep               # leave the machines running
  --name: string = "default"
] {
  $env.RUN_DIR = $runs | path expand -n | path join $name
  if $from == 1 {
    stop
    rm -rf $env.RUN_DIR
  }
  mkdir $env.RUN_DIR
  let source_file = $env.RUN_DIR | path join source.json
  if $from == 1 {
    (if $local { repo snapshot } else { repo github }) | save $source_file
  }
  let source = open $source_file
  $env.REPO_URL = $source.url
  $env.REPO_REF = $source.ref
  $env.TOOLS = $env.RUN_DIR | path join tools
  if $from == 1 {
    step "build the images and the CLI"
    ^nix build --out-link $env.TOOLS $"($source.flake)#test-tools"
    if $local { repo serve }
  }
  let start = date now
  try {
    if $from <= 1 and $through >= 1 { phase1 }
    if $from <= 2 and $through >= 2 { phase2 }
    if $from <= 3 and $through >= 3 { phase3 }
    if $from <= 4 and $through >= 4 { phase4 }
    print $"(ansi green)passed(ansi reset) in ((date now) - $start | format duration min)"
  } catch {|e|
    print $"(ansi red)failed(ansi reset) after ((date now) - $start | format duration min)\n($e.msg)\nconsoles: ($env.RUN_DIR)/vm*/console.log"
    if not $keep { stop }
    exit 1
  }
  if not $keep { stop }
}

# Stops the machines of a kept run.
def "main stop" [--name: string = "default"] {
  $env.RUN_DIR = $runs | path expand -n | path join $name
  stop
}

def stop [] {
  for name in [vm1 vm2 vm3] { vm kill $name }
  repo unserve
}
