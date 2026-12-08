// Package peercred asks the kernel which user is on the other end of a unix socket. The
// answer can't be forged by the peer, which makes it the one thing a local socket can trust.
package peercred

import (
	"net"

	"golang.org/x/sys/unix"
)

// UID is the user on the other end of c.
func UID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var serr error
	if err := raw.Control(func(fd uintptr) {
		var cred *unix.Ucred
		if cred, serr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); serr == nil {
			uid = cred.Uid
		}
	}); err != nil {
		return 0, err
	}
	return uid, serr
}
