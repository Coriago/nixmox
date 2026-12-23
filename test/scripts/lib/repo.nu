# Where the machines pull the GitOps repository from.

const root = path self ../../..

# The GitHub repository and branch of this checkout. Uncommitted or unpushed work
# is not part of it.
export def github [] {
  let url = ^git -C $root remote get-url origin | str trim
    | str replace "git@github.com:" "https://github.com/"
  let branch = ^git -C $root branch --show-current | str trim
  { url: $url, ref: $branch, flake: $"git+($url)?ref=($branch)&dir=test/repo" }
}

# A snapshot of the working tree, served to the machines from this computer.
export def snapshot [] {
  let dir = $env.RUN_DIR | path join served repo
  rm -rf $dir
  mkdir $dir
  ^git init -q -b main $dir
  let files = ^git -C $root ls-files -co --exclude-standard | lines
    | where {|f| $root | path join $f | path exists }
  $files | str join (char nl) | ^tar -C $root -cT - | ^tar -C $dir -x
  ^git -C $dir add -A
  ^git -C $dir -c user.name=test -c user.email=test@localhost commit -qm "working tree"
  # Guests reach this computer's loopback as 10.0.2.2.
  { url: "git://10.0.2.2:19418/repo", ref: main, flake: $"git+file://($dir)?dir=test/repo" }
}

export def serve [] {
  let served = $env.RUN_DIR | path join served
  let pid = $env.RUN_DIR | path join git-daemon.pid
  (^git daemon --detach --reuseaddr --listen=127.0.0.1 --port=19418 --export-all $"--base-path=($served)" $"--pid-file=($pid)" $served)
}

export def unserve [] {
  let file = $env.RUN_DIR | path join git-daemon.pid
  if ($file | path exists) {
    let pid = open --raw $file | str trim
    let args = $"/proc/($pid)/cmdline"
    if ($args | path exists) and (open --raw $args | decode utf-8 | str contains $env.RUN_DIR) { ^kill $pid }
    rm $file
  }
}
