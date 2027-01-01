package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	// EntryPort forwards scenario requests to the app.
	EntryPort = 7001
	// ControlPort is where the engine collects what was recorded.
	ControlPort = 7002

	ConfigPath  = "/gateway.json"
	appDialTime = 5 * time.Second
)

type Config struct {
	CA    CA     `json:"ca"`
	Stubs []Stub `json:"stubs"`
	// App is the address of the app on the inner network.
	App string `json:"app"`
	// Postgres is nil when the app has no database.
	Postgres *Postgres `json:"postgres,omitempty"`
	// MailPorts are extra ports to take mail on.
	MailPorts []int `json:"mail_ports,omitempty"`
	// Services are the names the app knows our services by.
	Services []string `json:"services,omitempty"`
	// Background is what an earlier start of the same side learned.
	Background []string `json:"background,omitempty"`
	// Token keeps the app from reading or clearing the record. It can reach the
	// control port, because both sit on the same network.
	Token string `json:"token"`
}

// Run is the gateway process. It ends when ctx does or when any listener fails.
func Run(ctx context.Context, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	certs, err := newIssuer(c.CA)
	if err != nil {
		return err
	}
	ports, err := Ports(c.Stubs)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	rec := &recorder{own: c.Services, background: map[string]bool{}}
	for _, key := range c.Background {
		rec.background[key] = true
	}
	var wg sync.WaitGroup
	start := func(name string, serve func() error) {
		wg.Go(func() {
			if err := serve(); err != nil && ctx.Err() == nil {
				cancel(fmt.Errorf("%s: %w", name, err))
			}
		})
	}

	dns, err := net.ListenPacket("udp4", fmt.Sprintf(":%d", dnsPort))
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { dns.Close() })
	start("dns", func() error { return serveDNS(dns, rec) })

	for port, scheme := range ports {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			return err
		}
		if scheme == "https" {
			l = newTLSListener(l, certs, rec)
		}
		start(fmt.Sprintf("port %d", port), func() error { return outbound{scheme, c.Stubs, rec}.serve(ctx, l) })
	}

	for _, port := range MailPorts(ports, c.MailPorts) {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			return err
		}
		context.AfterFunc(ctx, func() { l.Close() })
		start(fmt.Sprintf("mail port %d", port), func() error { return smtpServer{certs, rec, port == smtpsPort}.serve(l) })
	}

	if c.Postgres != nil {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", PostgresPort))
		if err != nil {
			return err
		}
		context.AfterFunc(ctx, func() { l.Close() })
		start("postgres", func() error { return pgProxy{*c.Postgres, certs, rec}.serve(l) })
	}

	entry, err := net.Listen("tcp", fmt.Sprintf(":%d", EntryPort))
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { entry.Close() })
	start("entry", func() error { return forward(entry, c.App) })

	// Last, so that an answer here means everything above is listening.
	control := &http.Server{Addr: fmt.Sprintf(":%d", ControlPort), Handler: controlHandler(c.Token, rec), ReadHeaderTimeout: 10 * time.Second}
	context.AfterFunc(ctx, func() { control.Close() })
	start("control", func() error {
		if err := control.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})

	<-ctx.Done()
	wg.Wait()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func controlHandler(token string, rec *recorder) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(http.ResponseWriter, *http.Request) {})
	answer := func(w http.ResponseWriter, r *http.Request, names []string, do func([]time.Duration) any) {
		times := make([]time.Duration, len(names))
		for i, name := range names {
			var err error
			if times[i], err = time.ParseDuration(r.FormValue(name)); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(do(times))
	}
	mux.HandleFunc("POST /drain", func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, []string{"quiet", "limit"}, func(d []time.Duration) any { return rec.drain(r.Context(), d[0], d[1]) })
	})
	mux.HandleFunc("POST /learn", func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, []string{"quiet", "limit", "watch"}, func(d []time.Duration) any { return rec.learn(r.Context(), d[0], d[1], d[2]) })
	})
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// forward passes bytes through untouched, so the app sees exactly what was sent.
func forward(l net.Listener, to string) error {
	for {
		in, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		go func() {
			defer in.Close()
			out, err := net.DialTimeout("tcp", to, appDialTime)
			if err != nil {
				return
			}
			defer out.Close()
			var wg sync.WaitGroup
			wg.Go(func() { pipe(out, in) })
			wg.Go(func() { pipe(in, out) })
			wg.Wait()
		}()
	}
}

// pipe closes only the writing half at the end. The other direction may still be busy.
func pipe(to, from net.Conn) {
	_, err := io.Copy(to, from)
	if c, ok := to.(*net.TCPConn); ok && err == nil {
		c.CloseWrite()
		return
	}
	to.Close()
	from.Close()
}
