package service

import "time"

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

// SetAnswerTimeout sets the bound on an answer of Handler, and returns the
// function that puts the earlier one back.
func SetAnswerTimeout(d time.Duration) (restore func()) {
	before := answerTimeout
	answerTimeout = d
	return func() { answerTimeout = before }
}

// SetDeliveryTimeout sets the bound on a delivery, and returns the function
// that puts the earlier one back.
func SetDeliveryTimeout(d time.Duration) (restore func()) {
	before := deliveryTimeout
	deliveryTimeout = d
	return func() { deliveryTimeout = before }
}

// ServeNamedIn is ServeNamed in a directory of the test's.
var ServeNamedIn = serveNamed

// A test sends no span to the realm that it runs in.
func init() { realmSocket = "/nonexistent/sealab.sock" }
