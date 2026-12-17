//go:build !linux

package main

import "runisle/internal/guestpty"

func supervise([]string) int { return guestpty.Unverified }
