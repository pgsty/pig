package postgres

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestTuneHostMemory(t *testing.T) {
	var want int
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.memsize").Output()
		if err != nil {
			t.Fatal(err)
		}
		var bytes uint64
		if _, err := fmt.Sscan(string(out), &bytes); err != nil {
			t.Fatal(err)
		}
		want = int(bytes / (1024 * 1024))
	case "linux":
		out, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			t.Skipf("no procfs memory data: %v", err)
		}
		_, total, _ := strings.Cut(string(out), "MemTotal:")
		var kb uint64
		if _, err := fmt.Sscanf(total, "%d kB", &kb); err != nil {
			t.Fatal(err)
		}
		want = int(kb / 1024)
	default:
		t.Skip("no host memory probe on this platform")
	}
	result := TuneResult(&Config{PgVersion: 19}, &TuneOptions{Profile: "oltp", CPU: 3, ShmemRatio: 0.25, DiskGB: 100})
	if !result.Success {
		t.Fatal(result.Message)
	}
	data := result.Data.(*TuneResultData)
	if data.Hardware.MemMB != want {
		t.Fatalf("memory = %dMB, want %dMB from host", data.Hardware.MemMB, want)
	}
	assertEqual(t, "effective_cache_size", data.Params["effective_cache_size"], mb(want-(want+3)/4))
}
