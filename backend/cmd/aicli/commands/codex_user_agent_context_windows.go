//go:build windows

package commands

import (
	"fmt"

	"golang.org/x/sys/windows/registry"
)

func codexHostOSVersion() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return "unknown"
	}
	defer key.Close()
	build, _, err := key.GetStringValue("CurrentBuildNumber")
	if err != nil || build == "" {
		return "unknown"
	}
	return fmt.Sprintf("10.0.%s", build)
}
