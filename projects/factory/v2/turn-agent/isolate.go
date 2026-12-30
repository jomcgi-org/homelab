// invariant: HOME-2806-7

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// The commands of a gate run the code of a candidate. They must not reach the
// runner that grades them (OPT-2). In an actor this needs more than a clean
// environment: the egress gateway adds the actor JWT to each HTTP request, so
// any process with the network of the actor can write to factory-artifacts.
//
// Each command therefore gets its own namespaces, which gVisor implements in the
// sentry, so an unprivileged user can create them with Systrap too:
//
//	network  loopback only. There is no route to the egress gateway.
//	PID      a new /proc. It shows neither turn-agent nor its environment, and
//	         the end of the command kills each process that it left.
//	mount    a new root with the system directories read-only, the exported tree
//	         at /src, and an empty /tmp. The workspace, the report, the other arm
//	         and /work are not there.
//	IPC      no shared memory with a process outside.
//
// It has no capability and cannot get one, also not from a setuid file. With a
// root turn-agent, it also gets another user ID. If a step fails, the command
// does not start and the turn has no report.
//
// What stays open: the test harness and the candidate share one sandbox, because
// the candidate runs inside the test binary (Gate 1) and inside the Envoy that the
// benchmark starts (Gate 2). Code that attacks the harness can fake the result of
// its own gate. It cannot reach the report, another run or a service. The review
// of the pull request and pr-checks must catch such a patch (OPT-6). The commands
// also share the CPU and the memory of the actor with the runner, so they can
// make a turn fail, and a failed turn is no decision (FACT-10).
const (
	isolatedSubcommand = "evaluate-command"
	isolatedSource     = "/src"
	isolatedReady      = "ready"
	// candidateID is the user of the command when turn-agent runs as root.
	candidateID = 65533
	// sandboxNamespaces has no CLONE_NEWNET, which only a command of the candidate gets.
	sandboxNamespaces = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS
)

// procOptional lets the unit tests run in a container that masks a part of
// /proc, where Linux refuses a new one. The command then sees an empty /proc.
var procOptional = false

// systemDirs hold the tools of the gates. All other directories stay hidden.
var systemDirs = []string{"bin", "etc", "lib", "lib32", "lib64", "opt", "sbin", "usr"}

// isolatedCommand gives the command that runs in new namespaces. root is an
// empty directory for the mounts. check reports, after the end of the command,
// whether the sandbox was complete when the command started.
func isolatedCommand(cmd *exec.Cmd, dir, root, command string) (started func(), check func() error, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Path, cmd.Args = self, []string{self, isolatedSubcommand, dir, root, command}
	cmd.Dir = "/"
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: sandboxNamespaces | syscall.CLONE_NEWNET}
	sandboxUser(cmd.SysProcAttr)
	check = func() error {
		defer r.Close()
		msg := make([]byte, 1024)
		n, _ := r.Read(msg)
		if got := string(msg[:n]); got != isolatedReady {
			return fmt.Errorf("the sandbox of the command is not complete: %q", got)
		}
		return nil
	}
	return func() { w.Close() }, check, nil
}

// sandboxUser maps the root of the new user namespace to a user without rights
// outside of it.
func sandboxUser(attr *syscall.SysProcAttr) {
	attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}}
	attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}
	if os.Geteuid() == 0 {
		attr.UidMappings[0].HostID, attr.GidMappings[0].HostID = candidateID, candidateID
		attr.GidMappingsEnableSetgroups = true // to drop the groups of root
		attr.Credential = &syscall.Credential{Uid: 0, Gid: 0}
	}
}

// exitCode gives the code of a command as a shell does.
func exitCode(state *os.ProcessState) int {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return state.ExitCode()
}

// isolatedMain is PID 1 of the namespaces. It returns the code of the command.
func isolatedMain(dir, root, command string) int {
	status := os.NewFile(3, "status")
	syscall.CloseOnExec(3)
	// Capabilities belong to a thread, and the command inherits those of the
	// thread that starts it.
	runtime.LockOSThread()
	fail := func(err error) int {
		fmt.Fprint(status, err)
		return 1
	}
	if err := enterSandbox(dir, root); err != nil {
		return fail(err)
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir, cmd.Env = isolatedSource, os.Environ()
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	fmt.Fprint(status, isolatedReady)
	status.Close()
	_ = cmd.Wait()
	return exitCode(cmd.ProcessState)
}

func enterSandbox(dir, root string) error {
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"loopback", loopbackUp},
		{"mounts", func() error { return mountSandbox(dir, root, isolatedSource) }},
		{"privileges", dropPrivileges},
	} {
		if err := step.run(); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return nil
}

// loopbackUp starts the only interface of the new network. gVisor has no
// SIOCSIFFLAGS, so this uses netlink, as `ip link set lo up` does.
func loopbackUp() error {
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		return err
	}
	if lo.Flags&net.FlagUp == 0 {
		if err := linkUp(lo.Index); err != nil {
			return err
		}
	}
	links, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Flags&net.FlagLoopback == 0 && link.Flags&net.FlagUp != 0 {
			return fmt.Errorf("the new network has the interface %s", link.Name)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	return l.Close()
}

func linkUp(index int) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	req := struct {
		syscall.NlMsghdr
		syscall.IfInfomsg
	}{
		syscall.NlMsghdr{Type: syscall.RTM_NEWLINK, Flags: syscall.NLM_F_REQUEST | syscall.NLM_F_ACK, Seq: 1},
		syscall.IfInfomsg{Family: syscall.AF_UNSPEC, Index: int32(index), Flags: syscall.IFF_UP, Change: syscall.IFF_UP},
	}
	req.Len = uint32(unsafe.Sizeof(req))
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&req)), unsafe.Sizeof(req))
	if err := syscall.Sendto(fd, raw, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	reply := make([]byte, 4096)
	n, _, err := syscall.Recvfrom(fd, reply, 0)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(reply[:n])
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Header.Type == syscall.NLMSG_ERROR && len(m.Data) >= 4 {
			if code := *(*int32)(unsafe.Pointer(&m.Data[0])); code != 0 {
				return syscall.Errno(-code)
			}
			return nil
		}
	}
	return errors.New("no answer from netlink")
}

// mountSandbox builds the new root and makes it the root of this process. It shows
// dir at source, and no other directory except systemDirs.
func mountSandbox(dir, root, source string) error {
	mount := func(source, target, fstype string, flags uintptr, data string) error {
		if err := syscall.Mount(source, target, fstype, flags, data); err != nil {
			return fmt.Errorf("mount %s: %w", target, err)
		}
		return nil
	}
	const noSetuid = syscall.MS_NOSUID | syscall.MS_NODEV
	// No mount below goes back to the namespace of the runner.
	if err := mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return err
	}
	if err := mount("tmpfs", root, "tmpfs", noSetuid, "mode=0755"); err != nil {
		return err
	}
	at := func(name string) string { return filepath.Join(root, name) }
	bind := func(source, target string, flags uintptr) error {
		if err := os.Mkdir(target, 0o755); err != nil {
			return err
		}
		return mount(source, target, "", syscall.MS_BIND|flags, "")
	}
	for _, name := range systemDirs {
		source := "/" + name
		info, err := os.Lstat(source)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return err
		case info.Mode()&os.ModeSymlink != 0: // such as /bin to usr/bin
			link, err := os.Readlink(source)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, at(name)); err != nil {
				return err
			}
		default:
			if err := bind(source, at(name), syscall.MS_REC); err != nil {
				return err
			}
		}
	}
	if err := bind(dir, at(source), 0); err != nil {
		return err
	}

	for _, d := range []struct {
		name, fstype, data string
		flags              uintptr
	}{
		{"proc", "proc", "", noSetuid | syscall.MS_NOEXEC},
		{"tmp", "tmpfs", "mode=1777", noSetuid},
		{"dev", "tmpfs", "mode=0755", syscall.MS_NOSUID},
	} {
		if err := os.Mkdir(at(d.name), 0o755); err != nil {
			return err
		}
		err := mount(d.fstype, at(d.name), d.fstype, d.flags, d.data)
		if err != nil && (d.name != "proc" || !procOptional || !errors.Is(err, syscall.EPERM)) {
			return err
		}
	}
	for _, name := range []string{"dev/null", "dev/zero", "dev/full", "dev/random", "dev/urandom"} {
		if err := os.WriteFile(at(name), nil, 0o600); err != nil {
			return err
		}
		if err := mount("/"+name, at(name), "", syscall.MS_BIND, ""); err != nil {
			return err
		}
	}
	if err := os.Mkdir(at("dev/shm"), 0o777); err != nil {
		return err
	}
	for name, link := range map[string]string{"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"} {
		if err := os.Symlink(link, at("dev/"+name)); err != nil {
			return err
		}
	}

	const old = ".old"
	if err := os.Mkdir(at(old), 0o700); err != nil {
		return err
	}
	if err := readOnlyDirs(root); err != nil {
		return err
	}
	if err := syscall.PivotRoot(root, at(old)); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	if err := syscall.Unmount("/"+old, syscall.MNT_DETACH); err != nil {
		return fmt.Errorf("unmount the old root: %w", err)
	}
	if err := os.Remove("/" + old); err != nil {
		return err
	}
	return readOnly("/", noSetuid)
}

func readOnly(target string, keep uintptr) error {
	if err := syscall.Mount("", target, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY|keep, ""); err != nil {
		return fmt.Errorf("remount %s: %w", target, err)
	}
	return nil
}

// readOnlyDirs makes each system directory below root read-only, with the mounts
// below it.
func readOnlyDirs(root string) error {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	seen := 0
	for line := range strings.Lines(string(raw)) {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return fmt.Errorf("bad line in mountinfo: %q", line)
		}
		target, options := unescapeMount(fields[4]), strings.Split(fields[5], ",")
		rel, inside := strings.CutPrefix(target, root+"/")
		first, _, _ := strings.Cut(rel, "/")
		if !inside || !slices.Contains(systemDirs, first) {
			continue
		}
		// The kernel refuses a remount that drops one of these flags.
		var keep uintptr
		for option, flag := range map[string]uintptr{"nosuid": syscall.MS_NOSUID, "nodev": syscall.MS_NODEV, "noexec": syscall.MS_NOEXEC, "noatime": syscall.MS_NOATIME} {
			if slices.Contains(options, option) {
				keep |= flag
			}
		}
		if err := readOnly(target, keep); err != nil {
			return err
		}
		seen++
	}
	if seen == 0 {
		return errors.New("mountinfo names no system directory")
	}
	return nil
}

// unescapeMount reads the octal escapes of a path in mountinfo.
func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

const (
	prSetDumpable   = 4
	prCapbsetDrop   = 24
	prSetNoNewPrivs = 38
	capabilityV3    = 0x20080522
)

func prctl(option, arg uintptr) error {
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, option, arg, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

// dropPrivileges removes each capability from the calling thread for good.
func dropPrivileges() error {
	// The command has the same user as this process, and must not trace it.
	if err := prctl(prSetDumpable, 0); err != nil {
		return err
	}
	if err := prctl(prSetNoNewPrivs, 1); err != nil {
		return err
	}
	for c := uintptr(0); c < 64; c++ {
		if err := prctl(prCapbsetDrop, c); errors.Is(err, syscall.EINVAL) && c > 0 {
			break // above the last capability of this kernel
		} else if err != nil {
			return fmt.Errorf("drop capability %s: %w", strconv.Itoa(int(c)), err)
		}
	}
	header := struct {
		version uint32
		pid     int32
	}{version: capabilityV3}
	var none [6]uint32
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&none)), 0); errno != 0 {
		return errno
	}
	return nil
}
