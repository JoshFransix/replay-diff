package side

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/JoshFransix/replay-diff/internal/config"
	"github.com/JoshFransix/replay-diff/internal/gateway"
	"github.com/JoshFransix/replay-diff/internal/play"
)

const (
	label        = "replay-diff.run"
	hostname     = "app"
	pollInterval = 250 * time.Millisecond

	gatewayTimeout = 20 * time.Second
)

type Docker struct{ api *client.Client }

func Connect(ctx context.Context) (*Docker, error) {
	api, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	if _, err := api.Ping(ctx, client.PingOptions{}); err != nil {
		api.Close()
		return nil, fmt.Errorf("cannot reach Docker, check that it is running: %w", err)
	}
	return &Docker{api}, nil
}

func (d *Docker) Close() error { return d.api.Close() }

func Label(runID string) string { return label + "=" + runID }

func ImageTag(runID, name string) string { return config.Tool + "/" + runID + ":" + name }

type Spec struct {
	RunID string
	Name  string
	Image string
	App   config.App
	// Memory is the limit in bytes. It must be equal on both sides.
	Memory  int64
	Gateway Gateway
	// Quiet and Settle say when a step counts as finished.
	Quiet, Settle time.Duration
	// Background is what this side was seen doing while idle.
	Background []string
	// Database is nil when the app has none.
	Database *Database
}

func (s Spec) name() string { return fmt.Sprintf("%s-%s-%s", config.Tool, s.RunID, s.Name) }

// Gateway is equal on both sides, down to the certificate authority.
type Gateway struct {
	Image     string
	CA        gateway.CA
	Stubs     []gateway.Stub
	MailPorts []int
	// Services are the names the app knows our services by.
	Services []string
}

// Side is one version of the app on a network where it can reach only its gateway.
type Side struct {
	Target     play.Target
	Record     gateway.Client
	docker     *Docker
	app        string
	gatewayIP  netip.Addr
	containers []string
	networks   []string
}

// StartError means the container ran but the app never became ready.
type StartError struct {
	Side   string
	Reason string
	Logs   string
	// Activity is what the app did before it failed. A call without a stub is a
	// common reason for not starting.
	Activity gateway.Activity
}

func (e *StartError) Error() string {
	msg := fmt.Sprintf("the %s app did not start: %s", e.Side, e.Reason)
	for _, c := range e.Activity.Calls {
		if c.Error != "" {
			msg += fmt.Sprintf("\nbefore that, %s: %s", c.URL, c.Error)
		} else if !c.Stubbed {
			msg += fmt.Sprintf("\nbefore that, it called %s %s, which has no stub", c.Method, c.URL)
		}
	}
	if e.Logs != "" {
		msg += "\n" + e.Logs
	}
	return msg
}

// Start creates fresh networks and containers and waits for the app. Starting again for
// each scenario is what resets files and memory. After a StartError nothing is left
// behind. After any other error the run is over and Cleanup removes the rest.
func (d *Docker) Start(ctx context.Context, s Spec) (*Side, error) {
	side, err := d.open(ctx, s)
	if err != nil {
		return nil, err
	}
	options, files, err := side.appContainer(ctx, s)
	if err != nil {
		return nil, err
	}
	if side.app, err = side.run(ctx, options, files); err != nil {
		return nil, fmt.Errorf("start the %s container: %w", s.Name, err)
	}
	if err := side.waitReady(ctx, s); err != nil {
		var failed *StartError
		if errors.As(err, &failed) {
			if e := side.Stop(ctx); e != nil {
				return nil, e
			}
		}
		return nil, err
	}
	return side, nil
}

// open creates the networks and the gateway, everything but the app itself.
func (d *Docker) open(ctx context.Context, s Spec) (*Side, error) {
	side := &Side{docker: d}
	inner, outer := s.name()+"-inner", s.name()+"-outer"
	// The app joins only the inner network, which has no way out. The gateway also
	// joins the outer one, because Docker cannot publish ports from an internal network.
	for _, n := range []struct {
		name     string
		internal bool
	}{{inner, true}, {outer, false}} {
		created, err := d.api.NetworkCreate(ctx, n.name, client.NetworkCreateOptions{
			Driver: "bridge", Internal: n.internal, Labels: map[string]string{label: s.RunID},
		})
		if err != nil {
			return nil, fmt.Errorf("create the %s network: %w", s.Name, err)
		}
		side.networks = append(side.networks, created.ID)
	}
	if err := side.startGateway(ctx, s, inner, outer); err != nil {
		return nil, fmt.Errorf("start the %s gateway: %w", s.Name, err)
	}
	return side, nil
}

func (s *Side) startGateway(ctx context.Context, spec Spec, inner, outer string) error {
	token := rand.Text()
	settings, err := json.Marshal(gateway.Config{
		CA: spec.Gateway.CA, Stubs: spec.Gateway.Stubs, Token: token,
		App:      fmt.Sprintf("%s:%d", hostname, spec.App.Port),
		Postgres: spec.Database.forGateway(),

		MailPorts: spec.Gateway.MailPorts, Services: spec.Gateway.Services, Background: spec.Background,
	})
	if err != nil {
		return err
	}
	entry, control := tcp(gateway.EntryPort), tcp(gateway.ControlPort)
	joined := map[string]*network.EndpointSettings{inner: {}, outer: {}}
	if spec.Database != nil {
		joined[spec.Database.network] = &network.EndpointSettings{}
	}
	local := []network.PortBinding{{HostIP: netip.MustParseAddr("127.0.0.1")}}
	id, err := s.run(ctx, client.ContainerCreateOptions{
		Name: spec.name() + "-gateway",
		Config: &container.Config{
			Image:        spec.Gateway.Image,
			Cmd:          []string{"gateway", gateway.ConfigPath},
			ExposedPorts: network.PortSet{entry: {}, control: {}},
			Labels:       map[string]string{label: spec.RunID},
		},
		HostConfig:       &container.HostConfig{PortBindings: network.PortMap{entry: local, control: local}},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: joined},
	}, map[string][]byte{gateway.ConfigPath: settings})
	if err != nil {
		return err
	}

	wait, cancel := context.WithTimeout(ctx, gatewayTimeout)
	defer cancel()
	for {
		got, err := s.docker.api.ContainerInspect(wait, id, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		c := got.Container
		if c.State != nil && !c.State.Running {
			return fmt.Errorf("it exited with code %d\n%s", c.State.ExitCode, s.docker.logs(ctx, id))
		}
		entryAddr, entryOK := published(c, entry)
		controlAddr, controlOK := published(c, control)
		if entryOK && controlOK {
			s.Target = play.Target{Addr: entryAddr, Port: spec.App.Port}
			s.Record = gateway.Client{Addr: controlAddr, Token: token, Quiet: spec.Quiet, Settle: spec.Settle}
			if s.Record.Ready(wait) == nil {
				end := c.NetworkSettings.Networks[inner]
				if end == nil || !end.IPAddress.IsValid() {
					return errors.New("it has no address on the inner network")
				}
				s.gatewayIP = end.IPAddress
				return nil
			}
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("it did not answer within %s\n%s", gatewayTimeout, s.docker.logs(ctx, id))
		case <-time.After(pollInterval):
		}
	}
}

func (s *Side) appContainer(ctx context.Context, spec Spec) (o client.ContainerCreateOptions, files map[string][]byte, err error) {
	image, err := s.docker.api.ImageInspect(ctx, spec.Image)
	if err != nil {
		return o, nil, fmt.Errorf("inspect the %s image: %w", spec.Name, err)
	}
	var fromImage []string
	if image.Config != nil {
		fromImage = image.Config.Env
	}
	if files, err = trustFiles(spec.Gateway.CA); err != nil {
		return o, nil, err
	}
	return client.ContainerCreateOptions{
		Name: spec.name() + "-app",
		Config: &container.Config{
			Hostname: hostname,
			Image:    spec.Image,
			Env:      environment(fromImage, spec.App.Env),
			Labels:   map[string]string{label: spec.RunID},
			// A health check in the image would call the app at moments of its own.
			Healthcheck: &container.HealthConfig{Test: []string{"NONE"}},
		},
		HostConfig: &container.HostConfig{
			Resources: container.Resources{Memory: spec.Memory},
			DNS:       []netip.Addr{s.gatewayIP},
			// Without this the search domains of the host leak in.
			DNSSearch: []string{"."},
		},
		NetworkingConfig: &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{spec.name() + "-inner": {Aliases: []string{hostname}}},
		},
	}, files, nil
}

func (s *Side) run(ctx context.Context, o client.ContainerCreateOptions, files map[string][]byte) (string, error) {
	created, err := s.docker.api.ContainerCreate(ctx, o)
	if err != nil {
		return "", err
	}
	s.containers = append(s.containers, created.ID)
	content, err := archive(files)
	if err != nil {
		return "", err
	}
	if _, err := s.docker.api.CopyToContainer(ctx, created.ID, client.CopyToContainerOptions{DestinationPath: "/", Content: content}); err != nil {
		return "", fmt.Errorf("copy files: %w", err)
	}
	_, err = s.docker.api.ContainerStart(ctx, created.ID, client.ContainerStartOptions{})
	return created.ID, err
}

func archive(files map[string][]byte) (io.Reader, error) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h := &tar.Header{Name: strings.TrimPrefix(name, "/"), Mode: 0o644, Size: int64(len(files[name]))}
		if err := w.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := w.Write(files[name]); err != nil {
			return nil, err
		}
	}
	return &b, w.Close()
}

func tcp(port uint16) network.Port {
	p, _ := network.PortFrom(port, network.TCP)
	return p
}

func (s *Side) waitReady(ctx context.Context, spec Spec) error {
	wait, cancel := context.WithTimeout(ctx, spec.App.Ready.Timeout)
	defer cancel()
	last := "nothing answered"
	for {
		got, err := s.docker.api.ContainerInspect(wait, s.app, client.ContainerInspectOptions{})
		if err != nil && wait.Err() == nil {
			return fmt.Errorf("inspect the %s container: %w", spec.Name, err)
		}
		if err == nil {
			if state := got.Container.State; state != nil && !state.Running {
				reason := fmt.Sprintf("the container exited with code %d", state.ExitCode)
				if state.OOMKilled {
					reason += " after it ran out of memory"
				}
				return s.startError(ctx, spec, reason)
			}
			status, err := probe(wait, s.Target, spec.App.Ready.Path)
			if err == nil && status < 400 {
				return nil
			}
			if err == nil {
				last = fmt.Sprintf("the last answer was status %d", status)
			}
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return s.startError(ctx, spec, fmt.Sprintf("GET %s was not ready after %s, %s", spec.App.Ready.Path, spec.App.Ready.Timeout, last))
		case <-time.After(pollInterval):
		}
	}
}

func published(c container.InspectResponse, port network.Port) (string, bool) {
	if c.NetworkSettings == nil {
		return "", false
	}
	for _, b := range c.NetworkSettings.Ports[port] {
		if b.HostPort != "" {
			return "127.0.0.1:" + b.HostPort, true
		}
	}
	return "", false
}

func probe(ctx context.Context, t play.Target, path string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client := t.Client()
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.URL(path), nil)
	if err != nil {
		return 0, err
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	_, err = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, err
}

func (s *Side) startError(ctx context.Context, spec Spec, reason string) error {
	// The app is gone or stuck, so there is nothing to wait for.
	record := s.Record
	record.Quiet, record.Settle = 0, 0
	activity, err := record.Drain(ctx)
	if err != nil {
		return err
	}
	return &StartError{Side: spec.Name, Reason: reason, Logs: explain(activity.Queries, s.docker.logs(ctx, s.app)), Activity: activity}
}

// explain puts the last failed query above the logs. Some runtimes print so much after
// an error that the reason itself is cut off.
func explain(queries []gateway.Query, logs string) string {
	for _, q := range slices.Backward(queries) {
		if q.Error != "" {
			return strings.TrimSpace("the last failed query got " + q.Error + "\n" + logs)
		}
	}
	return logs
}

func (d *Docker) logs(ctx context.Context, id string) string {
	raw, err := d.api.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: "60"})
	if err != nil {
		return "its logs could not be read: " + err.Error()
	}
	defer raw.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, io.LimitReader(raw, 64<<10)); err != nil && out.Len() == 0 {
		return "its logs could not be read: " + err.Error()
	}
	return strings.TrimSpace(out.String())
}

func (s *Side) Stop(ctx context.Context) error {
	for _, id := range slices.Backward(s.containers) {
		if _, err := s.docker.api.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			return fmt.Errorf("remove container: %w", err)
		}
	}
	for _, id := range s.networks {
		if _, err := s.docker.api.NetworkRemove(ctx, id, client.NetworkRemoveOptions{}); err != nil {
			return fmt.Errorf("remove network: %w", err)
		}
	}
	return nil
}

// Cleanup finds everything by label and not by what we remember creating, because an
// interrupted create call can leave something behind without returning its id.
func (d *Docker) Cleanup(ctx context.Context, runID string) error {
	var errs []error
	byRun := client.Filters{}.Add("label", Label(runID))
	containers, err := d.api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: byRun})
	errs = append(errs, err)
	for _, c := range containers.Items {
		_, err := d.api.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		errs = append(errs, err)
	}
	networks, err := d.api.NetworkList(ctx, client.NetworkListOptions{Filters: byRun})
	errs = append(errs, err)
	for _, n := range networks.Items {
		_, err := d.api.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{})
		errs = append(errs, err)
	}
	volumes, err := d.api.VolumeList(ctx, client.VolumeListOptions{Filters: byRun})
	errs = append(errs, err)
	for _, v := range volumes.Items {
		_, err := d.api.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{Force: true})
		errs = append(errs, err)
	}
	images, err := d.api.ImageList(ctx, client.ImageListOptions{Filters: byRun})
	errs = append(errs, err)
	for _, i := range images.Items {
		_, err := d.api.ImageRemove(ctx, i.ID, client.ImageRemoveOptions{Force: true})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
