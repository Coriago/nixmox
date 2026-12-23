# Phase 3: three servers without a bootstrap, and reinstalling a running host.

use lib/report.nu *
use lib/cli.nu *
use lib/vm.nu *
use lib/install.nu *

export def main [] {
  step "14. start vm3 as a normally installed, unjoined machine"
  vm create vm3 --image ($env.TOOLS | path join unjoined)
  vm start vm3
  wait "vm3 is online" 90sec { reachable vm3 }
  let before = vm3 health
  check "vm3 is unjoined and installed" ($before.membership == "unjoined" and $before.environment == "installed") $before

  step "15-16. vm3 asks to join; vm2 approves"
  vm3 enrollment request --address 192.168.50.1
  wait "the request reaches the cluster" 30sec { $before.nodeId in (vm2 enrollment list | where status == pending | get joiningNode.nodeId) }
  let request = vm2 enrollment list | where joiningNode.nodeId == $before.nodeId | first
  vm2 enrollment approve $request.id
  wait "vm3 is a member" 60sec { (vm3 health).membership == "member" and (reachable vm3) }

  step "17. promote vm3"
  vm1 host promote vm3 --wait
  wait "three servers, no bootstrap, R3" 120sec { settled --servers 3 --replicas 3 }
  check "the bootstrap server is gone" (vm1 host list | all {|h| not $h.bootstrapOwner })
  check "no peer is a bootstrap server" (vm1 cluster quorum | get peers.name | all {|n| not ($n | str starts-with "bootstrap") })

  step "18. describe vm3 with the recipe of vm2"
  describe-host vm3 $before.nodeId --modules [base nixmox]

  step "19. restart vm3 into the installer with kexec"
  let key = vm run vm3 cat /etc/ssh/ssh_host_ed25519_key.pub
  let launch = vm1 installer launch --host vm3 --installer vm --prepare prepare-kexec --build-host vm1 --wait
  check "vm3 came back in the installer as a member" ($launch.result.environment == "installer" and $launch.result.membershipStatus == "member") $launch.result
  check "vm3 was demoted" ((host vm3).status == "member")
  wait "the bootstrap server is back, R3" 120sec { settled --servers 3 --replicas 3 }
  check "one host runs the bootstrap server" ((vm1 host list | where bootstrapOwner | length) == 1)
  check "vm3 kept its node id" ((vm3 health).nodeId == $before.nodeId)

  step "20. install vm3 and make it stable again"
  install-host vm3 $before.nodeId
  check "vm3 kept its SSH host key" ((vm run vm3 cat /etc/ssh/ssh_host_ed25519_key.pub) == $key)
  vm1 host promote vm3 --wait
  wait "three servers, no bootstrap, R3" 120sec { settled --servers 3 --replicas 3 }
}
