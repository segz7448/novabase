package networking

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// dnsproxyd is the local Android DNS service used by Bionic for resNetworkSend.
// Network ID zero selects the calling UID's default network, retaining Android's
// VPN and Private DNS policy. Unlike Android properties or dumpsys it needs
// neither shell permissions nor a helper process.
func (r *Resolver) netdConnect(ctx context.Context, command string) (net.Conn, error) {
	conn, err := r.dial(ctx, "unix", r.native)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err == nil {
		_, err = io.WriteString(conn, command+"\x00")
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (r *Resolver) androidExchange(ctx context.Context, packet []byte) ([]byte, error) {
	conn, err := r.netdConnect(ctx, "resnsend 0 0 "+base64.StdEncoding.EncodeToString(packet))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var status int32
	if err = binary.Read(conn, binary.BigEndian, &status); err != nil {
		return nil, err
	}
	if status < 0 {
		switch syscall.Errno(-status) {
		case syscall.ENOSYS, syscall.EINVAL, syscall.ENOTCONN, syscall.ENETUNREACH:
			return nil, errUnavailable
		case syscall.EACCES, syscall.EPERM:
			return nil, errDenied
		default:
			return nil, errServer
		}
	}
	var n uint32
	if err = binary.Read(conn, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	if n < 12 || n > 65535 {
		return nil, errResponse
	}
	b := make([]byte, n)
	_, err = io.ReadFull(conn, b)
	return b, err
}

func (r *Resolver) networkID(parent context.Context) string {
	ctx, cancel := context.WithTimeout(parent, 60*time.Millisecond)
	defer cancel()
	conn, err := r.netdConnect(ctx, "getdnsnetid 0")
	if err != nil {
		return ""
	}
	defer conn.Close()
	reader := bufio.NewReaderSize(conn, 64)
	code, err := reader.ReadSlice(0)
	if err != nil || strings.TrimSpace(strings.TrimSuffix(string(code), "\x00")) != "222" {
		return ""
	}
	var id int32
	if binary.Read(reader, binary.BigEndian, &id) != nil || id < 0 {
		return ""
	}
	return strconv.FormatInt(int64(id), 10)
}
