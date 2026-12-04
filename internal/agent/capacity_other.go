//go:build !linux

package agent

func hostCapacity(string) (uint64, uint64) { return 0, 0 }
