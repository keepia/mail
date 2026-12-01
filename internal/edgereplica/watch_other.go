//go:build !linux

package edgereplica

import (
	"context"
	"errors"
)

func (*Loader) watch(context.Context, string) error {
	return errors.New("replica watcher requires Linux")
}
