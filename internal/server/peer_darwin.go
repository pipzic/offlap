package server

import "net"

// ours cannot be told on a Mac without the rights of an administrator.
func ours(net.Conn) bool { return true }
