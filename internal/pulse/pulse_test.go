package pulse

import "testing"

func TestParseSources(t *testing.T) {
	data := []byte(`[
	{"index":871,"state":"SUSPENDED","name":"alsa_output.usb-fifine.analog-stereo.3.monitor","description":"Monitor of fifine","owner_module":4294967295,"mute":false,
	 "volume":{"front-left":{"value":65536,"value_percent":"100%","db":"0.00 dB"}},"monitor_source":"alsa_output.usb-fifine.analog-stereo.3",
	 "properties":{"device.class":"monitor","device.name":"alsa_card.usb-fifine","device.api":"alsa"}},
	{"index":872,"state":"RUNNING","name":"alsa_input.usb-fifine.iec958-stereo","description":"fifine Microphone","owner_module":4294967295,"mute":true,
	 "volume":{"front-left":{"value":99957,"value_percent":"153%"},"front-right":{"value":99957,"value_percent":"151%"}},"monitor_source":"",
	 "properties":{"device.class":"sound","device.name":"alsa_card.usb-fifine","device.api":"alsa"}},
	{"index":1667,"state":"IDLE","name":"linuxmic_clear","description":"Clear Mic","owner_module":"536870913","mute":false,
	 "volume":{"mono":{"value_percent":"100%"}},"monitor_source":"","properties":{}}
	]`)
	srcs, err := ParseSources(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 3 {
		t.Fatalf("got %d sources", len(srcs))
	}
	mon, mic, clear := srcs[0], srcs[1], srcs[2]
	if !mon.Monitor || mon.Physical() {
		t.Errorf("monitor: %+v", mon)
	}
	if !mic.Physical() || mic.VolumePct != 152 || !mic.Mute || mic.Card != "alsa_card.usb-fifine" || mic.OwnerModule != -1 {
		t.Errorf("mic: %+v", mic)
	}
	if clear.Physical() || clear.OwnerModule != 536870913 {
		t.Errorf("virtual: %+v", clear)
	}
}

func TestParseModules(t *testing.T) {
	out := "536870912\tlibpipewire-module-rt\t{\n            nice.level    = -11\n            rt.prio       = 88\n        }\n" +
		"536870913\tmodule-always-sink\t\n" +
		"536870914\tmodule-echo-cancel\taec_method=webrtc source_name=linuxmic_clear\n"
	mods := ParseModules(out)
	if len(mods) != 3 {
		t.Fatalf("got %+v", mods)
	}
	if m := mods[2]; m.Index != 536870914 || m.Name != "module-echo-cancel" || m.Argument != "aec_method=webrtc source_name=linuxmic_clear" {
		t.Errorf("echo cancel: %+v", m)
	}
	if mods[1].Argument != "" {
		t.Errorf("empty argument: %+v", mods[1])
	}
}
