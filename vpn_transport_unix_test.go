//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestVPNTransportReceivesDescriptor(t *testing.T) {
	name := fmt.Sprintf("stillwind-test-%d", os.Getpid())
	server, err := net.ListenUnix("unix", &net.UnixAddr{Name: "@" + name, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := server.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	device, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()

	finished := make(chan error, 1)
	go func() {
		peer, err := server.AcceptUnix()
		if err != nil {
			finished <- err
			return
		}
		defer peer.Close()
		if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			finished <- err
			return
		}
		var request [3]byte
		if _, err := io.ReadFull(peer, request[:]); err != nil {
			finished <- err
			return
		}
		if request != [3]byte{'6', 5, 0} {
			finished <- fmt.Errorf("unexpected tunnel options %v", request)
			return
		}
		_, _, err = peer.WriteMsgUnix([]byte{'T'}, unix.UnixRights(int(device.Fd())), nil)
		finished <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	link, err := dialVPNTransport(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer link.close()
	descriptor, err := link.receiveTUN(androidTUNOptions{IPv6: true, MTU: 1280})
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(descriptor)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	flags, err := unix.FcntlInt(uintptr(descriptor), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("invalid descriptor flags %d: %v", flags, err)
	}
}
