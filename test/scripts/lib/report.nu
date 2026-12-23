# Reporting and waiting.

export def step [text: string] { print $"(ansi cyan)== ($text)(ansi reset)" }

# Fails the test unless the condition holds.
export def check [text: string, ok: bool, seen?: any] {
  if $ok {
    print $"   (ansi green)ok(ansi reset) ($text)"
  } else {
    error make -u { msg: $"check failed: ($text)\nseen: ($seen | to json)" }
  }
}

# Repeats a check until it returns true. Errors count as "not yet".
export def wait [text: string, limit: duration, condition: closure] {
  let start = date now
  mut last = ""
  loop {
    let result = try { { ok: (do $condition), error: "" } } catch {|e| { ok: false, error: $e.msg } }
    $last = $result.error
    if $result.ok == true {
      print $"   (ansi green)ok(ansi reset) ($text) \(((date now) - $start | format duration sec)\)"
      return
    }
    if ((date now) - $start) > $limit {
      error make -u { msg: $"timed out after ($limit): ($text)\nlast error: ($last)" }
    }
    sleep 1sec
  }
}
