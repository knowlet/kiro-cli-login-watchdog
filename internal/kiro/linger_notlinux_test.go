//go:build !linux

package kiro

import "testing"

func becomeChildSubreaper(t *testing.T) { t.Helper() }

func requireUnreapedExit(t *testing.T, _ string) { t.Helper() }
