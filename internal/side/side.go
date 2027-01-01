package side

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/JoshFransix/replay-diff/internal/play"
)

const (
	label        = "replay-diff.run"
	hostname     = "app"
	pollInterval = 250 * time.Millisecond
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
	Memory int64
}

type Side struct {
	Target    play.Target
	docker    *Docker
	container string
	network   string
}

// StartError means the container ran but the app never became ready.
type StartError struct {
	Side   string
	Reason string
	Logs   string
}

func (e *StartError) Error() string {
	msg := fmt.Sprintf("the %s app did not start: %s", e.Side, e.Reason)
	if e.Logs != "" {
		msg += "\n" + e.Logs
	}
	return msg
}

// Start creates a fresh network and container and waits for the app. Starting again
// for each scenario is what resets files and memory. After a StartError nothing is left
// behind. After any other error the run is over and Cleanup removes the rest.
func (d *Docker) Start(ctx context.Context, s Spec) (*Side, error) {
	labels := map[string]string{label: s.RunID}
	name := fmt.Sprintf("%s-%s-%s", config.Tool, s.RunID, s.Name)
	net, err := d.api.NetworkCreate(ctx, name, client.NetworkCreateOptions{Driver: "bridge", Labels: labels})
	if err != nil {
		return nil, fmt.Errorf("create the %s network: %w", s.Name, err)
	}
	side := &Side{docker: d, network: net.ID}

	port, ok := network.PortFrom(uint16(s.App.Port), network.TCP)
	if !ok {
		return nil, fmt.Errorf("port %d is not valid", s.App.Port)
	}
	created, err := d.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name + "-app",
		Config: &container.Config{
			Hostname:     hostname,
			Image:        s.Image,
			Env:          environment(s.App.Env),
			ExposedPorts: network.PortSet{port: {}},
			Labels:       labels,
		},
		HostConfig: &container.HostConfig{
			PortBindings: network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1")}}},
			Resources:    container.Resources{Memory: s.Memory},
		},
		NetworkingConfig: &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{name: {Aliases: []string{hostname}}},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create the %s container: %w", s.Name, err)
	}
	side.container = created.ID
	if _, err := d.api.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("start the %s container: %w", s.Name, err)
	}
	if err := side.waitReady(ctx, s, port); err != nil {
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

func (s *Side) waitReady(ctx context.Context, spec Spec, port network.Port) error {
	wait, cancel := context.WithTimeout(ctx, spec.App.Ready.Timeout)
	defer cancel()
	last := "nothing answered"
	for {
		got, err := s.docker.api.ContainerInspect(wait, s.container, client.ContainerInspectOptions{})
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
			if addr, ok := published(got.Container, port); ok {
				s.Target = play.Target{Addr: addr, Port: spec.App.Port}
				status, err := probe(wait, s.Target, spec.App.Ready.Path)
				if err == nil && status < 400 {
					return nil
				}
				if err == nil {
					last = fmt.Sprintf("the last answer was status %d", status)
				}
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
	e := &StartError{Side: spec.Name, Reason: reason}
	logs, err := s.docker.api.ContainerLogs(ctx, s.container, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: "20"})
	if err != nil {
		e.Logs = "its logs could not be read: " + err.Error()
		return e
	}
	defer logs.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, io.LimitReader(logs, 64<<10)); err != nil && out.Len() == 0 {
		e.Logs = "its logs could not be read: " + err.Error()
		return e
	}
	e.Logs = strings.TrimSpace(out.String())
	return e
}

func (s *Side) Stop(ctx context.Context) error {
	if _, err := s.docker.api.ContainerRemove(ctx, s.container, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
		return fmt.Errorf("remove container: %w", err)
	}
	if _, err := s.docker.api.NetworkRemove(ctx, s.network, client.NetworkRemoveOptions{}); err != nil {
		return fmt.Errorf("remove network: %w", err)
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
	images, err := d.api.ImageList(ctx, client.ImageListOptions{Filters: byRun})
	errs = append(errs, err)
	for _, i := range images.Items {
		_, err := d.api.ImageRemove(ctx, i.ID, client.ImageRemoveOptions{Force: true})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func environment(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}
