//go:build !linux || android

package sqlitereplica

func sharedClone(source, dest string) error { return errNoReflink }
