// This device proof only resolves the Brevo SMTP hostname and opens a TCP
// connection. It never authenticates, sends email, or changes settings.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/segz7448/novabase/tools/networking"
)

func main() {
	const smtp = "smtp-relay.brevo.com"
	r := networking.New(networking.Config{}, networking.DetectAndroid())
	status := r.Status()
	if status.Mode != "android-auto" {
		fmt.Println("AGT_PROBE_FAIL android_mode_not_selected")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	addresses, err := r.LookupIPAddr(ctx, smtp)
	if err != nil || len(addresses) == 0 {
		fmt.Printf("AGT_PROBE_FAIL dns reason=%s os=%s arch=%s\n", r.Status().LastFailureReason, runtime.GOOS, runtime.GOARCH)
		os.Exit(1)
	}
	fmt.Printf("AGT_PROBE_PASS brevo_dns records=%d os=%s arch=%s mode=%s\n", len(addresses), runtime.GOOS, runtime.GOARCH, status.Mode)
	tcpCtx, tcpCancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer tcpCancel()
	conn, err := r.DialContext(tcpCtx, "tcp", net.JoinHostPort(smtp, "587"))
	if err != nil {
		fmt.Println("AGT_PROBE_FAIL brevo_tcp_587")
		os.Exit(1)
	}
	conn.Close()
	fmt.Println("AGT_PROBE_PASS brevo_tcp_587 no_auth_or_mail")
}
