package main

import (
	"bytes"
	"context"
	"math/rand/v2"
	"net"
	"os"
	"syscall"
	"time"
	"unsafe"
)

func probePing(ctx context.Context, host string) Result {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return Result{Msg: say("Nom d'hôte introuvable (IPv4)")}
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMP)
	if err != nil {
		return Result{Msg: say("Ping non autorisé : %s", err)}
	}
	f := os.NewFile(uintptr(fd), "icmp")
	conn, err := net.FilePacketConn(f)
	f.Close()
	if err != nil {
		return Result{Msg: say("Ping impossible : %s", err)}
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	token := make([]byte, 16)
	for i := range token {
		token[i] = byte(rand.IntN(256))
	}
	packet := append([]byte{8, 0, 0, 0, 0, 0, 0, 1}, token...)
	start := time.Now()
	if _, err := conn.WriteTo(packet, &net.UDPAddr{IP: ips[0]}); err != nil {
		return Result{Msg: explain(err)}
	}
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			return Result{Msg: say("Pas de réponse au ping")}
		}
		if n >= 8 && buf[0] == 0 && bytes.Equal(buf[8:n], token) {
			ms := int(time.Since(start).Milliseconds())
			return Result{OK: true, Ms: ms, Msg: say("Réponse au ping")}
		}
	}
}

func diskUsage(path string) (used, total uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bs := uint64(st.Bsize)
	used = (st.Blocks - st.Bfree) * bs
	total = used + st.Bavail*bs
	return used, total
}

func disableEcho() (restore func(), ok bool) {
	var old syscall.Termios
	fd := os.Stdin.Fd()
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&old))); errno != 0 {
		return func() {}, false
	}
	quiet := old
	quiet.Lflag &^= syscall.ECHO
	syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&quiet)))
	return func() {
		syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&old)))
	}, true
}
