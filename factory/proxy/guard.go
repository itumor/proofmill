package proxy

import (
	"context"
	"errors"
	"net"
	"os"
	"time"
)

// guard succeeds when this pod cannot open new connections. It tries the address of the cluster's
// own API, which every pod knows and which answers wherever no network policy works. The argument
// says how long a policy may take, for example 45s.
func guard(ctx context.Context, args []string) error {
	wait := 45 * time.Second
	if len(args) > 0 {
		var err error
		if wait, err = time.ParseDuration(args[0]); err != nil {
			return err
		}
	}
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return errors.New("proxy: this is not a pod, so there is nothing to test")
	}
	return closed(ctx, net.JoinHostPort(host, port), wait)
}

func closed(ctx context.Context, addr string, wait time.Duration) error {
	end := time.Now().Add(wait)
	for quiet := 0; time.Now().Before(end); { // a policy may need a moment before it works
		c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
		if err == nil {
			c.Close()
			quiet = 0
		} else if ctx.Err() != nil {
			return ctx.Err()
		} else if quiet++; quiet == 2 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("proxy: this pod can reach other addresses")
}
