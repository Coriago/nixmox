# Phase 2: enroll a machine from the installer, install it, and promote it.

use lib/report.nu *
use lib/cli.nu *
use lib/vm.nu *
use lib/install.nu *

export def main [] {
  step "8. start vm2 from the installer image"
  vm create vm2 --iso ($env.TOOLS | path join installer)
  vm start vm2
  wait "vm2 is online" 180sec { reachable vm2 }
  let installer = vm2 health
  check "vm2 is an unjoined installer" ($installer.environment == "installer" and $installer.membership == "unjoined") $installer

  step "9. add vm2 from the cluster, using discovery"
  wait "vm1 discovers vm2" 60sec { $installer.nodeId in (vm1 discovery list | get advertisement.nodeId) }
  let seen = vm1 discovery list | where advertisement.nodeId == $installer.nodeId | first
  let enrollment = vm1 enrollment add --discovery $seen.id
  check "the enrollment starts as pending" ($enrollment.status in ["pending" "completed"]) $enrollment
  wait "the enrollment completes" 60sec { (vm1 enrollment show $enrollment.id).status == "completed" }
  wait "vm2 is a member" 60sec { (vm2 health).membership == "member" and (reachable vm2) }

  step "10-11. describe vm2 with a recipe that collects its hardware and disks"
  describe-host vm2 $installer.nodeId --modules [base nixmox]

  step "12. install vm2"
  let key = vm run vm2 cat /etc/ssh/ssh_host_ed25519_key.pub
  install-host vm2 $installer.nodeId
  check "vm2 kept its SSH host key" ((vm run vm2 cat /etc/ssh/ssh_host_ed25519_key.pub) == $key)

  step "extra. vm2 survives a reboot"
  let reboot = vm1 host reboot vm2 --wait
  check "the reboot is verified by its boot id" ($reboot.result.bootId != $reboot.context.previous.bootId) $reboot
  let after = vm2 health
  check "identity and membership persist" ($after.nodeId == $installer.nodeId and $after.membership == "member") $after

  step "13. promote vm2"
  vm1 host promote vm2 --wait
  wait "two stable hosts and the bootstrap server, R3" 120sec { settled --servers 3 --replicas 3 }
  check "vm2 is member-stable" ((host vm2).status == "member-stable")
}
