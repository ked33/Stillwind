//go:build android || linux

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type vpnTransport struct {
	conn *net.UnixConn
	mu   sync.Mutex
}

func dialVPNTransport(ctx context.Context, name string) (*vpnTransport, error) {
	if name == "" {
		return nil, errors.New("Android VPN 服务地址为空")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", "@"+name)
	if err != nil {
		return nil, err
	}
	socket := conn.(*net.UnixConn)
	if err := verifyVPNSocketUID(socket); err != nil {
		socket.Close()
		return nil, err
	}
	return &vpnTransport{conn: socket}, nil
}

func verifyVPNSocketUID(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var opErr error
	err = raw.Control(func(fd uintptr) {
		peer, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			opErr = err
		} else if peer.Uid != uint32(os.Getuid()) {
			opErr = errors.New("Android VPN 服务不属于当前应用")
		}
	})
	return errors.Join(err, opErr)
}

func (vpn *vpnTransport) receiveTUN(options androidTUNOptions) (int, error) {
	vpn.mu.Lock()
	defer vpn.mu.Unlock()
	if err := vpn.conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return -1, err
	}
	defer vpn.conn.SetDeadline(time.Time{})
	request := []byte{'4', 0, 0, 0, byte(len(options.Packages))}
	if options.IPv6 {
		request[0] = '6'
	}
	binary.BigEndian.PutUint16(request[1:3], uint16(options.MTU))
	if options.OnlyPackages {
		request[3] = 1
	}
	for _, name := range options.Packages {
		request = append(request, byte(len(name)))
		request = append(request, name...)
	}
	if options.ProxyPort < 0 || options.ProxyPort > 65535 || len(options.ProxyHost) > 255 {
		return -1, errors.New("Android 系统 HTTP 代理设置无效")
	}
	request = append(request, byte(options.ProxyPort>>8), byte(options.ProxyPort), byte(len(options.ProxyHost)))
	request = append(request, options.ProxyHost...)
	if n, err := vpn.conn.Write(request); err != nil {
		return -1, err
	} else if n != len(request) {
		return -1, io.ErrShortWrite
	}

	var header [1]byte
	oob := make([]byte, unix.CmsgSpace(8))
	n, control, flags, _, err := vpn.conn.ReadMsgUnix(header[:], oob)
	if err != nil {
		return -1, err
	}
	messages, err := unix.ParseSocketControlMessage(oob[:control])
	if err != nil {
		return -1, err
	}
	var descriptors []int
	for _, message := range messages {
		rights, err := unix.ParseUnixRights(&message)
		if err == nil {
			descriptors = append(descriptors, rights...)
		}
	}
	if n != 1 || header[0] != 'T' || flags&unix.MSG_CTRUNC != 0 || len(descriptors) != 1 || descriptors[0] <= 0 {
		for _, fd := range descriptors {
			_ = unix.Close(fd)
		}
		return -1, errors.New("Android VPN 未返回有效的 TUN 文件描述符")
	}
	unix.CloseOnExec(descriptors[0])
	return descriptors[0], nil
}

func (vpn *vpnTransport) protect(_ string, _ string, socket syscall.RawConn) error {
	vpn.mu.Lock()
	defer vpn.mu.Unlock()
	if err := vpn.conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	defer vpn.conn.SetDeadline(time.Time{})

	var sendErr error
	if err := socket.Control(func(fd uintptr) {
		n, _, err := vpn.conn.WriteMsgUnix([]byte{'P'}, unix.UnixRights(int(fd)), nil)
		sendErr = err
		if err == nil && n != 1 {
			sendErr = io.ErrShortWrite
		}
	}); err != nil {
		return err
	}
	if sendErr != nil {
		vpn.conn.Close()
		return sendErr
	}
	var reply [1]byte
	if _, err := io.ReadFull(vpn.conn, reply[:]); err != nil {
		vpn.conn.Close()
		return err
	}
	if reply[0] != 'A' {
		return errors.New("Android VPN 无法保护出站套接字")
	}
	return nil
}

func (vpn *vpnTransport) close() error {
	if raw, err := vpn.conn.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { _ = unix.Shutdown(int(fd), unix.SHUT_RDWR) })
	}
	return vpn.conn.Close()
}

func (vpn *vpnTransport) waitForDisconnect() {
	raw, err := vpn.conn.SyscallConn()
	if err != nil {
		return
	}
	descriptor := -1
	if err := raw.Control(func(fd uintptr) {
		descriptor, _ = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil || descriptor < 0 {
		return
	}
	defer unix.Close(descriptor)
	poll := []unix.PollFd{{Fd: int32(descriptor), Events: unix.POLLRDHUP}}
	for {
		if _, err := unix.Poll(poll, -1); !errors.Is(err, unix.EINTR) {
			return
		}
	}
}
