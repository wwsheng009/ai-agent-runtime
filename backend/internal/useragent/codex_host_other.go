//go:build !windows

package useragent

func hostOSVersion() string { return "unknown" }
