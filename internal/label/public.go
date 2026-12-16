//go:build cgo

package label

type streams struct{}

func (*streams) init()  {}
func (*streams) close() {}
