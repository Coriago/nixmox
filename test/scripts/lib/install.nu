# Steps shared by the machines that are installed through a recipe.

use report.nu *
use cli.nu *
use vm.nu *

# Creates the configuration of a machine step by step, as an operator would.
export def describe-host [name: string, id: string, --modules: list<string>] {
  vm1 configuration create --name $name --repo e2e --recipe host --field $"Name=($name)" --wait
  let chosen = vm1 configuration update $name --field $"TargetHost=($id)" --wait
  check "only the disk and modules are open" (($chosen.configuration.pending | columns | sort) == ["Disk" "Modules"]) $chosen.configuration.pending
  let form = vm1 configuration show $name
  let disks = $form.fields | where name == Disk | first | get options.value
  check "the disk of the machine is offered" ($disks == ["/dev/vda"]) $disks
  let complete = vm1 configuration update $name --field Disk=/dev/vda --field $"Modules=($modules | to json -r)"
  check "the configuration is complete" $complete.configuration.canRender $complete
  let files = vm1 configuration render $name
  check "the hardware was collected" ($files.contents | get $"hosts/($name)/hardware.nix" | str contains "virtio") $files.files
}

# Formats and installs a machine that runs an installer. vm1 builds the system.
export def install-host [name: string, id: string] {
  let task = vm1 install --host $id --configuration $name --build-host vm1 --wait
  check "cluster connection, generation and identity are valid" ($task.result.validation == {
    clusterConnected: true, expectedGenerationActive: true, identityPreserved: true
  }) $task.result
  let health = nixmox-health $name
  check $"($name) is an installed member" ($health.environment == "installed" and $health.membership == "member" and $health.nodeId == $id) $health
  check "the root file system is on the disk" ((vm run $name findmnt -no SOURCE / | str trim) == "/dev/vda2")
}

def nixmox-health [name: string] {
  match $name { "vm2" => (vm2 health), "vm3" => (vm3 health) }
}
