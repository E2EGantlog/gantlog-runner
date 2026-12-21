// gantlog-runner corre los trabajos de los pipelines de Gantlog (HU-223, ADR-0085) en tus máquinas.
//
//	gantlog-runner register --url https://app.gantlog.com --tenant <empresa> --token grt_… --name <nombre>
//	gantlog-runner run
//	gantlog-runner install | uninstall | status | version
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/E2EGantlog/gantlog-runner/internal/client"
	"github.com/E2EGantlog/gantlog-runner/internal/config"
	"github.com/E2EGantlog/gantlog-runner/internal/runner"
	"github.com/E2EGantlog/gantlog-runner/internal/service"
	"github.com/E2EGantlog/gantlog-runner/internal/version"
)

const usage = `gantlog-runner: runs Gantlog CI/CD jobs on this machine.

Commands:
  register    register this machine with a registration token from Gantlog
  run         ask Gantlog for jobs and run them (foreground)
  install     install as a service that starts with the machine (systemd, launchd or a Windows scheduled task)
  uninstall   remove the service
  status      show the configuration, whether Gantlog accepts the runner and the service state
  unregister  remove this runner from Gantlog and delete its token from the config
  version     print the version

Run «gantlog-runner <command> -h» for its options. The config file defaults to %s
(GANTLOG_RUNNER_CONFIG changes it).
`

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, config.DefaultPath())
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "register":
		err = register(os.Args[2:])
	case "run":
		err = run(os.Args[2:])
	case "install":
		err = install(os.Args[2:])
	case "uninstall":
		var msg string
		msg, err = service.Uninstall()
		if err == nil {
			fmt.Println(msg)
		}
	case "status":
		err = status(os.Args[2:])
	case "unregister":
		err = unregister(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("gantlog-runner %s (%s, %s/%s)\n", version.Version, version.Commit, runtime.GOOS, runtime.GOARCH)
	case "help", "-h", "--help":
		fmt.Printf(usage, config.DefaultPath())
	default:
		fmt.Fprintf(os.Stderr, usage, config.DefaultPath())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func register(args []string) error {
	fs := flag.NewFlagSet("register", flag.ExitOnError)
	path := fs.String("config", config.DefaultPath(), "config file")
	url := fs.String("url", "https://app.gantlog.com", "Gantlog address")
	tenant := fs.String("tenant", "", "your company in Gantlog (the part after /git/ in clone URLs)")
	token := fs.String("token", os.Getenv("GANTLOG_REGISTRATION_TOKEN"), "registration token (grt_…); also GANTLOG_REGISTRATION_TOKEN")
	host, _ := os.Hostname()
	name := fs.String("name", host, "name shown in Gantlog")
	executor := fs.String("executor", "docker", "docker or shell")
	tags := fs.String("tags", "", "comma-separated tags (jobs with tags only run on runners that have them all)")
	untagged := fs.Bool("run-untagged", true, "also take jobs without tags")
	concurrency := fs.Int("concurrency", 1, "jobs at a time (1-16)")
	image := fs.String("docker-image", "alpine:3", "default image for jobs without image (docker executor)")
	workDir := fs.String("work-dir", "", "folder for job checkouts (default: a temp folder)")
	shell := fs.String("shell", "", "shell executor: bash, sh, powershell or pwsh (default: bash, or powershell on Windows)")
	fs.Parse(args)
	if *token == "" {
		fmt.Fprint(os.Stderr, "Registration token (grt_…): ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		*token = strings.TrimSpace(line)
	}
	if *tenant == "" || !strings.HasPrefix(*token, "grt_") {
		return errors.New("--tenant and a registration token (grt_…) are required: copy them from Gantlog › Runners")
	}
	c := &config.Config{URL: strings.TrimRight(*url, "/"), Tenant: *tenant, Name: *name, Executor: *executor,
		Tags: split(*tags), RunUntagged: *untagged, Concurrency: *concurrency, DockerImage: *image, WorkDir: *workDir,
		Shell: *shell, Token: "grn_pending"}
	if err := c.Validate(); err != nil {
		return err
	}
	api := client.New(c.URL, c.Tenant, "")
	reg, err := api.Register(context.Background(), client.RegisterRequest{Token: *token, Name: c.Name, Tags: c.Tags,
		RunUntagged: c.RunUntagged, Executor: c.Executor, OS: runtime.GOOS, Arch: runtime.GOARCH, Concurrency: c.Concurrency})
	if err != nil {
		return err
	}
	c.ID, c.Token = reg.ID, reg.Token
	if err := config.Save(*path, c); err != nil {
		return err
	}
	fmt.Printf("Runner «%s» registered. Config saved in %s (only you can read it).\n", c.Name, *path)
	fmt.Println("Next: «gantlog-runner install» to start it with the machine, or «gantlog-runner run» to try it now.")
	return nil
}

func load(args []string, name string) (*config.Config, *flag.FlagSet, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	path := fs.String("config", config.DefaultPath(), "config file")
	fs.Parse(args)
	c, err := config.Load(*path)
	if err != nil {
		return nil, fs, err
	}
	return c, fs, c.Validate()
}

func run(args []string) error {
	c, _, err := load(args, "run")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("gantlog-runner %s «%s» (%s executor, %d at a time) waiting for jobs from %s", version.Version, c.Name,
		c.Executor, c.Concurrency, c.URL)
	r := &runner.Runner{Config: c, API: client.New(c.URL, c.Tenant, c.Token)}
	err = r.Run(ctx)
	log.Print("stopped")
	return err
}

func install(args []string) error {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	path := fs.String("config", config.DefaultPath(), "config file")
	user := fs.String("user", "", "Linux user that runs the service (default root; it needs access to docker)")
	fs.Parse(args)
	if _, err := config.Load(*path); err != nil {
		return fmt.Errorf("%w (run «gantlog-runner register» first)", err)
	}
	msg, err := service.Install(service.Options{Config: *path, User: *user})
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

func status(args []string) error {
	c, _, err := load(args, "status")
	if err != nil {
		return err
	}
	fmt.Printf("runner:   %s (%s executor, tags: %s)\n", c.Name, c.Executor, strings.Join(c.Tags, ", "))
	fmt.Printf("gantlog:  %s, company %s\n", c.URL, c.Tenant)
	if err := client.New(c.URL, c.Tenant, c.Token).Verify(context.Background()); err != nil {
		fmt.Printf("token:    ✗ %v\n", err)
	} else {
		fmt.Println("token:    ✓ accepted")
	}
	fmt.Printf("service:  %s\n", service.Status())
	return nil
}

func unregister(args []string) error {
	fs := flag.NewFlagSet("unregister", flag.ExitOnError)
	path := fs.String("config", config.DefaultPath(), "config file")
	fs.Parse(args)
	c, err := config.Load(*path)
	if err != nil {
		return err
	}
	if err := client.New(c.URL, c.Tenant, c.Token).Unregister(context.Background()); err != nil &&
		!errors.Is(err, client.ErrUnauthorized) {
		return err
	}
	if err := os.Remove(*path); err != nil {
		return err
	}
	fmt.Println("Runner removed from Gantlog and its config deleted.")
	return nil
}

func split(s string) []string {
	out := []string{}
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}
