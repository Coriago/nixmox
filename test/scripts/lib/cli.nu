# The nixmox CLI, connected to one of the machines. Answers are JSON.
#   vm1 host list        vm2 enrollment list

use vm.nu api-port

def --wrapped nixmox [name: string, ...args: string] {
  let out = ^($env.TOOLS | path join nixmox) --json --endpoint $"http://127.0.0.1:(api-port $name)" ...$args | complete
  if $out.exit_code != 0 {
    error make -u { msg: $"($name) nixmox ($args | str join ' ')\n($out.stderr | str trim | lines | last 25 | str join (char nl))" }
  }
  # Streams print one document per line.
  let documents = $out.stdout | from json --objects
  if ($documents | length) > 1 { $documents } else { $documents | get -o 0 }
}

export def --wrapped vm1 [...args: string] { nixmox vm1 ...$args }
export def --wrapped vm2 [...args: string] { nixmox vm2 ...$args }
export def --wrapped vm3 [...args: string] { nixmox vm3 ...$args }

# One host of the cluster, by name, as another machine sees it.
export def host [name: string, --via: string = "vm1"] {
  nixmox $via host list | where name == $name | first
}

# True when the NATS servers and all replicas are where they belong.
export def settled [--servers: int, --replicas: int, --via: string = "vm1"] {
  let q = nixmox $via cluster quorum
  $q.settled and $q.online == $servers and $q.size == $servers and $q.replicas == $replicas
}

export def reachable [name: string] {
  (nixmox $name health).status == "online"
}
