# Phase 1: cluster creation, GitOps, deployment and recipes on one machine.

use lib/report.nu *
use lib/cli.nu *
use lib/vm.nu *

export def main [] {
  step "1-2. start vm1; it is in no cluster"
  vm create vm1 --image ($env.TOOLS | path join vm1) --memory 8192
  vm start vm1
  wait "vm1 is online" 90sec { reachable vm1 }
  check "vm1 is unjoined" ((vm1 health).membership == "unjoined")

  step "3. create a cluster"
  vm1 cluster create --name e2e
  wait "one stable host with a bootstrap server, R2" 60sec { settled --servers 2 --replicas 2 }
  let me = host vm1
  check "vm1 is member-stable and runs the bootstrap server" ($me.status == "member-stable" and $me.bootstrapOwner) $me
  check "the cluster cache has a signing key" ((vm1 cache show).publicKey | str starts-with "nixmox-")
  let metrics = vm1 host metrics vm1 --count 3 | get resourceMetrics | flatten | get scopeMetrics | flatten | get metrics | flatten | get name
  check "usage and capacity are streamed" ("system.memory.usage" in $metrics and "system.memory.limit" in $metrics) $metrics

  step "4. track the repository"
  vm1 repo add $env.REPO_URL --ref $env.REPO_REF --root-dir test/repo --name e2e
  wait "configurations, recipes and installers are found" 180sec {
    let found = [
      ...(vm1 configuration list | get name)
      ...(vm1 recipe list | get name)
      ...(vm1 installer list | get id)
    ]
    ["vm1" "unjoined" "host" "modules" "vm"] | all {|n| $n in $found }
  }

  step "5. deploy the configuration vm1 to vm1"
  vm1 host configuration vm1 --configuration vm1
  let deploy = vm1 deploy --host vm1
  wait "the deployment waits for review" 300sec { (vm1 task show $deploy.id).status == "manual-review" }
  let review = (vm1 task show $deploy.id).review.outputId
  let diff = vm1 task output $deploy.id $review
  check "the review compares two systems" ($diff.current.storePath =~ "nixos-system-vm1" and $diff.proposed.storePath =~ "nixos-system-vm1") $diff
  vm1 task approve $deploy.id --output $review
  wait "the deployment succeeds" 120sec { (vm1 task show $deploy.id).status == "succeeded" }
  check "the reviewed system runs" ((vm run vm1 readlink /run/current-system | str trim) == $diff.proposed.storePath)

  step "6-7. install the test package through a recipe"
  let created = vm1 configuration create --name vm1-testpkg --repo e2e --recipe modules --field Name=vm1-testpkg --field Base=vm1 --wait
  check "the choice of modules is still open" ("Modules" in $created.configuration.pending) $created.configuration.pending
  let complete = vm1 configuration update vm1-testpkg --field 'Modules=["testpkg"]'
  check "the configuration is complete" $complete.configuration.canRender $complete
  check "vm1 has no test package yet" ((do -i { vm run vm1 nixmox-testpkg } | complete).exit_code != 0)
  let done = vm1 deploy --host vm1 --configuration vm1-testpkg --approve --wait
  check "the package is installed" ((vm run vm1 nixmox-testpkg | str trim) == "deployed by nixmox")
  let added = (vm1 task output $done.id $done.review.outputId).packages
  check "the review names the added package" ($added.added.name == ["nixmox-testpkg"]) $added

  step "extra. roll back and forward"
  let back = vm1 rollback --host vm1 --wait
  check "the previous generation runs" ($back.result.storePath == $diff.proposed.storePath) $back.result
  vm1 deploy --host vm1 --approve --wait
  check "the package is back" ((vm run vm1 nixmox-testpkg | str trim) == "deployed by nixmox")
}
