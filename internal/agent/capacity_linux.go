package agent

import "golang.org/x/sys/unix"

func hostCapacity(dir string) (memory, disk uint64) {
	var sys unix.Sysinfo_t
	if unix.Sysinfo(&sys) == nil {
		memory = uint64(sys.Totalram) * uint64(sys.Unit)
	}
	var stat unix.Statfs_t
	if unix.Statfs(dir, &stat) == nil {
		disk = stat.Bavail * uint64(stat.Bsize)
	}
	return memory, disk
}
