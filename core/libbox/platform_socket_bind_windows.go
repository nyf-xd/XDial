//go:build windows

package libbox

import (
	"encoding/binary"
	"errors"

	"golang.org/x/sys/windows"
)

// Windows binds an outbound socket to one interface with IP_UNICAST_IF /
// IPV6_UNICAST_IF. Without it, automatic route installation sends the data
// plane's own sockets back into its own Wintun adapter.
//
// IP_UNICAST_IF takes the interface index in network byte order; IPV6_UNICAST_IF
// takes it in host order. A failure for one family is expected because the
// option only exists for the socket's address family.
const (
	ipUnicastIf   = 31
	ipv6UnicastIf = 31
)

func bindSocketToInterface(fd int, index int) error {
	handle := windows.Handle(fd)
	swapped := int(binary.BigEndian.Uint32([]byte{byte(index), byte(index >> 8), byte(index >> 16), byte(index >> 24)}))
	v4 := windows.SetsockoptInt(handle, windows.IPPROTO_IP, ipUnicastIf, swapped)
	v6 := windows.SetsockoptInt(handle, windows.IPPROTO_IPV6, ipv6UnicastIf, index)
	if v4 != nil && v6 != nil {
		return errors.Join(v4, v6)
	}
	return nil
}
