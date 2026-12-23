package wifi

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	got := parse(`:Home:WPA2:40
*:Home:WPA2:71
::WPA2:90
:Caf\:e \\o/::33
`)
	want := []Network{
		{SSID: "Home", Security: "wpa2", SignalPercent: 71, Connected: true},
		{SSID: `Caf:e \o/`, Security: "open", SignalPercent: 33},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}
