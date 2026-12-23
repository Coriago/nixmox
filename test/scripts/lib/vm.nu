# Virtual machines, run directly with QEMU. Each has two network cards:
#   cluster0  shared by all machines; vm1 gives out addresses
#   manage0   internet access, and forwarded ports for these scripts

const lan = "230.77.0.1:47777"

export def api-port [name: string] { 18080 + (number $name) }
def ssh-port [name: string] { 22200 + (number $name) }
def number [name: string] { $name | str replace "vm" "" | into int }
def dir [name: string] { $env.RUN_DIR | path join $name }

# Creates the disk of a machine: a copy of an image, or an empty disk.
export def "vm create" [name: string, --image: path, --iso: path, --memory: int = 6144] {
  let dir = dir $name
  mkdir $dir
  let disk = $dir | path join disk.qcow2
  if $image != null {
    let base = glob ($image | path join "*.qcow2") | first
    ^qemu-img create -q -f qcow2 -F qcow2 -b $base $disk 24G
  } else {
    ^qemu-img create -q -f qcow2 $disk 24G
  }
  cp ($env.TOOLS | path join firmware-variables | path expand) ($dir | path join efi-variables)
  chmod u+w ($dir | path join efi-variables)
  { memory: $memory, iso: $iso } | save -f ($dir | path join machine.json)
}

# Switches a machine on.
export def "vm start" [name: string] {
  let dir = dir $name
  let machine = open ($dir | path join machine.json)
  let iso = if $machine.iso != null {
    [-cdrom (glob ($machine.iso | path join iso "*.iso") | first)]
  } else { [] }
  let id = number $name
  (^qemu-system-x86_64
    -name $name -machine q35 -accel kvm -cpu host -smp 4 -m $machine.memory
    -display none -daemonize -pidfile ($dir | path join pid)
    -serial $"file:($dir | path join console.log)"
    -drive $"if=pflash,format=raw,readonly=on,file=($env.TOOLS | path join firmware)"
    -drive $"if=pflash,format=raw,file=($dir | path join efi-variables)"
    -drive $"if=virtio,format=qcow2,discard=unmap,file=($dir | path join disk.qcow2)"
    -netdev $"socket,id=lan,mcast=($lan),localaddr=127.0.0.1"
    -device $"virtio-net-pci,netdev=lan,addr=0x5,mac=52:54:00:50:00:0($id)"
    -netdev $"user,id=wan,hostfwd=tcp:127.0.0.1:(api-port $name)-:8080,hostfwd=tcp:127.0.0.1:(ssh-port $name)-:22"
    -device $"virtio-net-pci,netdev=wan,addr=0x6,mac=52:54:00:51:00:0($id)"
    -device virtio-rng-pci
    ...$iso)
}

export def "vm running" [name: string] {
  let file = dir $name | path join pid
  if not ($file | path exists) { return false }
  let args = $"/proc/(open --raw $file | str trim)/cmdline"
  # The pid could belong to another program by now.
  ($args | path exists) and (open --raw $args | decode utf-8 | str contains (dir $name))
}

# Pulls the plug.
export def "vm kill" [name: string] {
  if (vm running $name) { ^kill -9 (open --raw (dir $name | path join pid) | str trim) }
}

# Runs a command inside a machine. Only checks use this; changes go through the CLI.
export def --wrapped "vm run" [name: string, ...command: string] {
  let key = dir $name | path join ssh-key
  if not ($key | path exists) {
    cp ($env.TOOLS | path join ssh-key | path expand) $key
    chmod 600 $key
  }
  (^ssh -i $key -p (ssh-port $name) -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR
    -o ConnectTimeout=5 root@127.0.0.1 ...$command)
}
