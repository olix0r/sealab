package service

// SetRealmSocket sets the socket of the realm that a server sends its spans
// through, and returns the function that puts the earlier one back.
func SetRealmSocket(path string) (restore func()) {
	before := realmSocket
	realmSocket = path
	return func() { realmSocket = before }
}

// SetMaxConns sets the bound on the connections of a server, and returns the
// function that puts the earlier one back.
func SetMaxConns(n int64) (restore func()) {
	before := maxConns
	maxConns = n
	return func() { maxConns = before }
}

// A test sends no span to the realm that it runs in.
func init() { realmSocket = "/nonexistent/sealab.sock" }
