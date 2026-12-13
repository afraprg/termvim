package agent

import "syscall"

// osVersion reports the macOS version, e.g. "macOS 15.2".
func osVersion() string {
	v, err := syscall.Sysctl("kern.osproductversion")
	if err != nil || v == "" {
		return "macOS"
	}
	return "macOS " + v
}
