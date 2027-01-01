//go:build windows

package api

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// gatewayInterfaces names the network interfaces that have a default
// gateway: the ones a phone on the same network can reach this machine
// through. Names match net.Interface.Name (the adapter's friendly name).
func gatewayInterfaces() map[string]bool {
	out := map[string]bool{}
	size := uint32(15 * 1024)
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]byte, size)
		aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, aa, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return out
		}
		for a := aa; a != nil; a = a.Next {
			if a.FirstGatewayAddress != nil && a.OperStatus == windows.IfOperStatusUp {
				out[windows.UTF16PtrToString(a.FriendlyName)] = true
			}
		}
		return out
	}
	return out
}
