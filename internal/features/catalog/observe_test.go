package catalog

import "testing"

func TestParseDisks(t *testing.T) {
	disks, err := parseDisks([]byte(`{"blockdevices":[
		{"path":"/dev/loop0","size":100,"type":"loop","ro":true,"mountpoints":["/x"]},
		{"path":"/dev/sr0","size":100,"type":"rom","ro":false,"mountpoints":[null]},
		{"path":"/dev/zram0","size":100,"type":"disk","ro":false,"mountpoints":["[SWAP]"]},
		{"path":"/dev/sdb","size":0,"type":"disk","ro":false,"mountpoints":[null]},
		{"path":"/dev/vda","size":25769803776,"type":"disk","model":null,"ro":false,"mountpoints":[null]},
		{"path":"/dev/nvme0n1","size":2000398934016,"type":"disk","model":" Fast ","ro":false,"mountpoints":[null],
		 "children":[{"path":"/dev/nvme0n1p1","size":1,"type":"part","ro":false,"mountpoints":["/boot"]}]}]}`),
		map[string]string{"/dev/nvme0n1": "/dev/disk/by-id/nvme-fast"})
	if err != nil || len(disks) != 2 {
		t.Fatalf("disks = %+v, %v", disks, err)
	}
	if d := disks[0]; d.Path != "/dev/vda" || d.InUse || d.Size != "25.76GB" {
		t.Errorf("empty disk: %+v", d)
	}
	if d := disks[1]; d.Path != "/dev/disk/by-id/nvme-fast" || !d.InUse || d.Model != "Fast" || d.Size != "2TB" && d.Size != "2.000TB" {
		t.Errorf("used disk: %+v", d)
	}
}

func TestGitHubURL(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:a/b.git": "https://github.com/a/b", "https://github.com/a/b": "https://github.com/a/b",
		"https://github.com.evil.org/a/b": "", "https://gitlab.com/a/b": "",
	} {
		if got, ok := githubURL(in); got != want || ok != (want != "") {
			t.Errorf("%s = %q, %t", in, got, ok)
		}
	}
	if got := branchName("a b/../c;d"); got != "a-b----c-d" {
		t.Errorf("branch name = %q", got)
	}
}
