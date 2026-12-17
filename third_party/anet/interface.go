// Copyright (c) 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license in LICENSE.

// Package anet provides the standard-library fallback entry points used by
// Pion stdnet. NovaBase's IPv4-only calls set their bound interface explicitly.
package anet

import "net"

func Interfaces() ([]net.Interface, error)                             { return net.Interfaces() }
func InterfaceAddrs() ([]net.Addr, error)                              { return net.InterfaceAddrs() }
func InterfaceAddrsByInterface(ifi *net.Interface) ([]net.Addr, error) { return ifi.Addrs() }
func SetAndroidVersion(uint)                                           {}
