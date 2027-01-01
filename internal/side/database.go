package side

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/JoshFransix/replay-diff/internal/config"
	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const (
	databaseHost    = "replay-diff-database"
	databaseFolder  = "/replay-diff-data"
	databaseTimeout = 90 * time.Second
	stopTimeout     = 60
)

// Database is one side's server. It lives for the whole run, unlike the app.
type Database struct {
	docker  *Docker
	service config.Database
	id      string
	network string
}

// PrepareDatabases migrates and seeds on base, copies the result to head and runs
// head's migrations over it. Seeders often use random data, so seeding each side on its
// own would make every row differ. A StartError for head means its migrations failed.
func (d *Docker) PrepareDatabases(ctx context.Context, base, head *Spec, service config.Database) error {
	baseVolume, err := d.volume(ctx, base)
	if err != nil {
		return err
	}
	if base.Database, err = d.startDatabase(ctx, base, service, baseVolume); err != nil {
		return err
	}
	for _, command := range []string{base.App.Migrate, base.App.Seed} {
		if err := d.task(ctx, *base, command); err != nil {
			return err
		}
	}

	// Copying the files of a stopped server keeps the order of rows, sequences and
	// roles. A dump and restore would not.
	timeout := stopTimeout
	if _, err := d.api.ContainerStop(ctx, base.Database.id, client.ContainerStopOptions{Timeout: &timeout}); err != nil {
		return fmt.Errorf("stop the base database: %w", err)
	}
	headVolume, err := d.volume(ctx, head)
	if err != nil {
		return err
	}
	if err := d.copyVolume(ctx, base.RunID, service.Image, baseVolume, headVolume); err != nil {
		return fmt.Errorf("copy the database to head: %w", err)
	}
	if _, err := d.api.ContainerStart(ctx, base.Database.id, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start the base database again: %w", err)
	}
	if err := base.Database.waitReady(ctx); err != nil {
		return err
	}
	if head.Database, err = d.startDatabase(ctx, head, service, headVolume); err != nil {
		return err
	}
	if err := d.task(ctx, *head, head.App.Migrate); err != nil {
		return err
	}
	return errors.Join(base.Database.keepClean(ctx), head.Database.keepClean(ctx))
}

func (d *Docker) volume(ctx context.Context, s *Spec) (string, error) {
	created, err := d.api.VolumeCreate(ctx, client.VolumeCreateOptions{
		Name: s.name() + "-data", Labels: map[string]string{label: s.RunID},
	})
	if err != nil {
		return "", fmt.Errorf("create the %s volume: %w", s.Name, err)
	}
	return created.Volume.Name, nil
}

func (d *Docker) startDatabase(ctx context.Context, s *Spec, service config.Database, volume string) (*Database, error) {
	labels := map[string]string{label: s.RunID}
	db := &Database{docker: d, service: service, network: s.name() + "-data"}
	if _, err := d.api.NetworkCreate(ctx, db.network, client.NetworkCreateOptions{Driver: "bridge", Internal: true, Labels: labels}); err != nil {
		return nil, fmt.Errorf("create the %s database network: %w", s.Name, err)
	}
	created, err := d.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: s.name() + "-database",
		Config: &container.Config{
			Image: service.Image,
			// Nothing here has to survive a power cut. Autovacuum would do work at
			// moments of its own choosing.
			Cmd: []string{"postgres", "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "synchronous_commit=off", "-c", "autovacuum=off"},
			Env: []string{
				"POSTGRES_DB=" + service.Name,
				"POSTGRES_USER=" + service.User,
				"POSTGRES_PASSWORD=" + service.Password,
				"PGDATA=" + databaseFolder + "/files",
			},
			Labels: labels,
		},
		HostConfig: &container.HostConfig{
			Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: databaseFolder}},
		},
		NetworkingConfig: &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{db.network: {Aliases: []string{databaseHost}}},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create the %s database: %w", s.Name, err)
	}
	db.id = created.ID
	if _, err := d.api.ContainerStart(ctx, db.id, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("start the %s database: %w", s.Name, err)
	}
	return db, db.waitReady(ctx)
}

func (d *Docker) copyVolume(ctx context.Context, runID, image, from, to string) error {
	created, err := d.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: fmt.Sprintf("%s-%s-copy", config.Tool, runID),
		Config: &container.Config{
			Image:      image,
			Entrypoint: []string{"cp", "-a", "/from/.", "/to/"},
			User:       "0",
			Labels:     map[string]string{label: runID},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: "none",
			Mounts: []mount.Mount{
				{Type: mount.TypeVolume, Source: from, Target: "/from", ReadOnly: true},
				{Type: mount.TypeVolume, Source: to, Target: "/to"},
			},
		},
	})
	if err != nil {
		return err
	}
	if _, err := d.api.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return err
	}
	code, err := d.waitExit(ctx, created.ID)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("cp exited with code %d\n%s", code, d.logs(ctx, created.ID))
	}
	_, err = d.api.ContainerRemove(ctx, created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	return err
}

func (d *Docker) waitExit(ctx context.Context, id string) (int64, error) {
	wait := d.api.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case r := <-wait.Result:
		if r.Error != nil {
			return 0, errors.New(r.Error.Message)
		}
		return r.StatusCode, nil
	case err := <-wait.Error:
		return 0, err
	}
}

func (db *Database) waitReady(ctx context.Context) error {
	wait, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()
	for {
		got, err := db.docker.api.ContainerInspect(wait, db.id, client.ContainerInspectOptions{})
		if err != nil {
			return fmt.Errorf("inspect the database: %w", err)
		}
		if state := got.Container.State; state != nil && !state.Running {
			return fmt.Errorf("the database exited with code %d\n%s", state.ExitCode, db.docker.logs(ctx, db.id))
		}
		// Over TCP, because while the image sets itself up it runs a temporary server
		// that listens only on a socket.
		if _, err := db.exec(wait, "pg_isready", "-q", "-h", "127.0.0.1", "-U", db.service.User, "-d", db.service.Name); err == nil {
			return nil
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("the database was not ready after %s\n%s", databaseTimeout, db.docker.logs(ctx, db.id))
		case <-time.After(pollInterval):
		}
	}
}

// keepClean sets the prepared database aside as the copy every scenario starts from.
func (db *Database) keepClean(ctx context.Context) error {
	return db.sql(ctx,
		fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s'`, db.service.Name),
		fmt.Sprintf(`ALTER DATABASE "%s" RENAME TO "%s"`, db.service.Name, config.CleanDatabase),
	)
}

// Reset gives the app a fresh copy of the prepared database under its usual name.
func (db *Database) Reset(ctx context.Context) error {
	oid := func(name string) string {
		return fmt.Sprintf(`(SELECT oid FROM pg_database WHERE datname = '%s')`, name)
	}
	return db.sql(ctx,
		fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, db.service.Name),
		fmt.Sprintf(`CREATE DATABASE "%s" TEMPLATE "%s"`, db.service.Name, config.CleanDatabase),
		// A template does not carry over ALTER DATABASE ... SET.
		fmt.Sprintf(`INSERT INTO pg_db_role_setting SELECT %s, setrole, setconfig FROM pg_db_role_setting WHERE setdatabase = %s`,
			oid(db.service.Name), oid(config.CleanDatabase)),
	)
}

// sql runs each statement on its own. The names in them come from the config, which
// allows only plain identifiers.
func (db *Database) sql(ctx context.Context, statements ...string) error {
	command := []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", db.service.User, "-d", "postgres"}
	for _, s := range statements {
		command = append(command, "-c", s)
	}
	if out, err := db.exec(ctx, command...); err != nil {
		return fmt.Errorf("prepare the database: %w\n%s", err, out)
	}
	return nil
}

func (db *Database) exec(ctx context.Context, command ...string) (string, error) {
	api := db.docker.api
	created, err := api.ExecCreate(ctx, db.id, client.ExecCreateOptions{AttachStdout: true, AttachStderr: true, Cmd: command})
	if err != nil {
		return "", err
	}
	attached, err := api.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return "", err
	}
	defer attached.Close()
	stop := context.AfterFunc(ctx, attached.Close)
	defer stop()
	var out bytes.Buffer
	_, err = stdcopy.StdCopy(&out, &out, attached.Reader)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	done, err := api.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return "", err
	}
	if done.ExitCode != 0 {
		return strings.TrimSpace(out.String()), fmt.Errorf("%s exited with code %d", command[0], done.ExitCode)
	}
	return out.String(), nil
}

// task runs a command in the app image, with the network and settings the app has.
func (d *Docker) task(ctx context.Context, s Spec, command string) error {
	if command == "" {
		return nil
	}
	side, err := d.open(ctx, s)
	if err != nil {
		return err
	}
	options, files, err := side.appContainer(ctx, s)
	if err != nil {
		return err
	}
	options.Config.Entrypoint = []string{"sh", "-c"}
	options.Config.Cmd = []string{command}
	if side.app, err = side.run(ctx, options, files); err != nil {
		return fmt.Errorf("run %q on %s: %w", command, s.Name, err)
	}
	code, err := d.waitExit(ctx, side.app)
	if err != nil {
		return err
	}
	var failed error
	if code != 0 {
		failed = side.startError(ctx, s, fmt.Sprintf("%q exited with code %d", command, code))
	}
	if err := side.Stop(ctx); err != nil {
		return err
	}
	return failed
}

func (db *Database) forGateway() *gateway.Postgres {
	if db == nil {
		return nil
	}
	return &gateway.Postgres{Name: db.service.Host, Upstream: fmt.Sprintf("%s:%d", databaseHost, gateway.PostgresPort)}
}
