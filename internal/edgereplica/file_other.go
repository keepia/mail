//go:build !unix

package edgereplica

func readReplica(string) ([]byte, error) { return nil, errInvalid }
