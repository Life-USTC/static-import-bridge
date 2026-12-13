//go:build !linux

package bridge

func watchQueue(string) (<-chan struct{}, func()) { return nil, func() {} }
