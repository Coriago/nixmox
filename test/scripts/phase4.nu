# Phase 4: losing and removing hosts, disaster recovery and destruction.

use lib/report.nu *
use lib/cli.nu *
use lib/vm.nu *

export def main [] {
  step "21. shut down vm3"
  vm1 host shutdown vm3 --wait
  wait "vm3 is off" 60sec { not (vm running vm3) }
  wait "the cluster works without vm3" 60sec { (vm1 cluster quorum).online == 2 and (reachable vm1) and (reachable vm2) }
  check "vm3 stays member-stable" ((host vm3).status == "member-stable")

  step "22. shut down vm2, which costs the quorum"
  let refused = try { vm1 host shutdown vm2 --wait; "" } catch {|e| $e.msg }
  check "a normal shutdown is refused" ($refused | str contains "lose quorum") $refused
  try { vm1 host shutdown vm2 --force } catch { print "   the answer was lost together with the quorum" }
  wait "vm2 is off" 60sec { not (vm running vm2) }
  wait "vm1 reports the lost cluster" 60sec { (vm1 health).checks.cluster.status == "unhealthy" }

  step "23. start vm2 and vm3 again"
  vm start vm2
  vm start vm3
  wait "the cluster recovers" 180sec { (settled --servers 3 --replicas 3) and (reachable vm2) and (reachable vm3) }

  step "normal removal of vm3"
  vm1 host remove vm3 --wait
  wait "vm3 is unjoined" 60sec { (vm3 health).membership == "unjoined" }
  check "vm3 is not a member any more" ((vm1 host list | get name | sort) == ["vm1" "vm2"])
  wait "two stable hosts and the bootstrap server" 120sec { settled --servers 3 --replicas 3 }

  step "force removal of vm3 while it is gone"
  let id = (vm3 health).nodeId
  vm3 enrollment request --address 192.168.50.1
  wait "vm3 asks to join again" 30sec { (vm1 enrollment list | where status == pending | length) == 1 }
  vm1 enrollment approve (vm1 enrollment list | where status == pending | first).id
  wait "vm3 is a member" 60sec { (vm3 health).membership == "member" }
  vm kill vm3
  wait "the cluster notices" 90sec { not (host vm3).online }
  vm1 host remove vm3 --force --wait
  check "the removal is recorded" ($id in (vm1 removal list | get nodeId))
  vm start vm3
  wait "vm3 learns about its removal" 120sec { (vm3 health).membership == "unjoined" }
  vm1 removal clear $id

  step "disaster recovery: vm2 is lost, together with the quorum"
  let lost = (host vm2).nodeId
  let owner = vm1 host list | where bootstrapOwner | first
  if $owner.name == "vm1" {
    # vm1 with its bootstrap would survive alone; make vm1 the minority.
    vm1 host demote vm1 --wait
    wait "vm2 is the only server" 120sec { settled --servers 2 --replicas 2 --via vm2 }
    vm2 host promote vm1 --wait
    wait "vm1 is a server again" 120sec { settled --servers 3 --replicas 3 --via vm2 }
  }
  vm kill vm2
  wait "the quorum is lost" 60sec { (vm1 health).checks.cluster.status == "unhealthy" }
  vm1 cluster recover --confirm (vm1 health).clusterId --node $lost
  wait "vm1 carries the cluster, with a bootstrap server" 180sec { settled --servers 2 --replicas 2 }
  wait "vm2 is removed" 60sec { (vm1 host list | get name) == ["vm1"] }

  step "destroy the cluster"
  vm1 cluster destroy --confirm (vm1 health).clusterId
  wait "vm1 is unjoined" 30sec { (vm1 health).membership == "unjoined" }
  vm1 cluster create --name again
  check "a new cluster starts empty" ((vm1 repo list | length) == 0)
}
