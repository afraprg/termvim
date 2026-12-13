package policy

import (
	"path"
	"slices"
	"strings"
)

// readOnly lists programs that only read state (with any arguments).
var readOnly = map[string]bool{}

func init() {
	for _, p := range strings.Fields(`
ls ll la pwd echo printf cat head tail wc grep egrep fgrep rg ag ack stat file which whereis type
date cal uname whoami id groups hostname uptime df du ps pgrep lsof netstat ifconfig ipconfig route
dig nslookup host ping traceroute whois arp jq yq sort uniq cut tr column paste fold fmt nl rev tac
diff cmp comm md5 md5sum shasum sha1sum sha256sum cksum base64 xxd hexdump od strings tree realpath
readlink dirname basename test [ true false sleep nproc sw_vers system_profiler ioreg vm_stat iostat
tldr locale tput tty seq expr bc factor mdfind mdls otool nm lipo getconf fd lsd eza exa`) {
		readOnly[p] = true
	}
}

// rule rates a program from its arguments.
type rule func(args []string) (risk, reason string)

func has(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f {
				return true
			}
		}
	}
	return false
}

// hasShort reports whether a combined short-option argument (like -rf)
// contains any of the letters.
func hasShort(args []string, letters string) bool {
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], letters) {
			return true
		}
	}
	return false
}

func firstNonFlag(args []string) (string, []string) {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a, args[i+1:]
		}
	}
	return "", nil
}

func sub(ro, med, high []string, name string) rule {
	return func(args []string) (string, string) {
		s, _ := firstNonFlag(args)
		switch {
		case s == "" || slices.Contains(ro, s):
			return Low, ""
		case slices.Contains(high, s):
			return High, name + " " + s + " deletes or overwrites data"
		case slices.Contains(med, s):
			return Medium, name + " " + s + " changes state"
		}
		return Medium, name + " " + s + " is not known to be read-only"
	}
}

var rules = map[string]rule{
	"rm": func(a []string) (string, string) {
		for _, x := range a {
			if p := protectedPath(x); p != "" || x == "/" || x == "~" || x == "*" || x == "." || x == ".." {
				return High, "deletes " + x
			}
		}
		if hasShort(a, "rRf") || has(a, "--recursive", "--force") {
			return High, "deletes files recursively or forcibly (rm -r/-f)"
		}
		return Medium, "deletes files"
	},
	"rmdir":    fixed(Medium, "deletes directories"),
	"unlink":   fixed(Medium, "deletes a file"),
	"shred":    fixed(High, "destroys file contents"),
	"srm":      fixed(High, "destroys file contents"),
	"dd":       fixed(High, "writes raw data (dd)"),
	"mkfs":     fixed(High, "formats a file system"),
	"newfs":    fixed(High, "formats a file system"),
	"fdisk":    fixed(High, "changes disk partitions"),
	"gpt":      fixed(High, "changes disk partitions"),
	"diskutil": sub([]string{"list", "info", "activity", "listFilesystems", "apfs"}, nil, nil, "diskutil"),
	"shutdown": fixed(High, "shuts down or restarts the Mac"),
	"reboot":   fixed(High, "restarts the Mac"),
	"halt":     fixed(High, "stops the Mac"),
	"launchctl": func(a []string) (string, string) {
		s, _ := firstNonFlag(a)
		if s == "list" || s == "print" || s == "blame" || s == "" {
			return Low, ""
		}
		return High, "changes background services (launchctl " + s + ")"
	},
	"defaults": func(a []string) (string, string) {
		s, _ := firstNonFlag(a)
		if s == "read" || s == "domains" || s == "find" || s == "read-type" || s == "" {
			return Low, ""
		}
		return High, "changes system or app preferences (defaults " + s + ")"
	},
	"crontab": func(a []string) (string, string) {
		if has(a, "-l") {
			return Low, ""
		}
		return High, "changes scheduled jobs (crontab)"
	},
	"security": func(a []string) (string, string) {
		s, _ := firstNonFlag(a)
		if strings.HasPrefix(s, "find-") || s == "dump-keychain" || s == "export" {
			return High, "reads keychain secrets"
		}
		if s == "list-keychains" || s == "show-keychain-info" {
			return Low, ""
		}
		return High, "changes the keychain or security settings"
	},
	"csrutil": fixed(High, "changes System Integrity Protection"), "spctl": fixed(High, "changes Gatekeeper"),
	"nvram": fixed(High, "changes firmware variables"), "systemsetup": fixed(High, "changes system settings"),
	"networksetup": func(a []string) (string, string) {
		s, _ := firstNonFlag(a)
		if strings.HasPrefix(s, "-list") || strings.HasPrefix(s, "-get") {
			return Low, ""
		}
		for _, x := range a {
			if strings.HasPrefix(x, "-list") || strings.HasPrefix(x, "-get") {
				return Low, ""
			}
		}
		return High, "changes network settings"
	},
	"scutil": func(a []string) (string, string) {
		if has(a, "--set") {
			return High, "changes system names"
		}
		return Low, ""
	},
	"pmset": func(a []string) (string, string) {
		if len(a) > 0 && a[0] == "-g" {
			return Low, ""
		}
		return High, "changes power settings"
	},
	"softwareupdate": func(a []string) (string, string) {
		if has(a, "-l", "--list") {
			return Low, ""
		}
		return High, "installs system updates"
	},
	"chmod": func(a []string) (string, string) {
		if hasShort(a, "R") || has(a, "777", "a+rwx", "-R") {
			return High, "changes permissions recursively or makes files world-writable"
		}
		return Medium, "changes file permissions"
	},
	"chown": func(a []string) (string, string) {
		if hasShort(a, "R") {
			return High, "changes ownership recursively"
		}
		return Medium, "changes file ownership"
	},
	"chflags": fixed(Medium, "changes file flags"),
	"kill":    killRule, "pkill": killRule, "killall": killRule,
	"mv": func(a []string) (string, string) {
		for _, x := range a {
			if p := protectedPath(x); p != "" {
				return High, "moves files in " + p
			}
		}
		return Medium, "moves or renames files"
	},
	"cp": func(a []string) (string, string) {
		for _, x := range a {
			if p := protectedPath(x); p != "" {
				return High, "copies into " + p
			}
		}
		return Medium, "copies files"
	},
	"ln":       fixed(Medium, "creates links"),
	"mkdir":    fixed(Medium, "creates directories"),
	"touch":    fixed(Medium, "creates or updates files"),
	"truncate": fixed(Medium, "truncates files"),
	"tee": func(a []string) (string, string) {
		for _, x := range a {
			if p := protectedPath(x); p != "" {
				return High, "writes to " + p
			}
		}
		if _, rest := firstNonFlag(a); len(a) == 0 || (len(rest) == 0 && allFlags(a)) {
			return Low, ""
		}
		return Medium, "writes to files (tee)"
	},
	"sed": func(a []string) (string, string) {
		if hasShort(a, "i") || has(a, "--in-place") {
			return Medium, "edits files in place (sed -i)"
		}
		return Low, ""
	},
	"awk":  awkRule,
	"gawk": awkRule,
	"find": func(a []string) (string, string) {
		if has(a, "-delete") {
			return High, "deletes files (find -delete)"
		}
		if has(a, "-exec", "-execdir", "-ok", "-okdir") {
			return Medium, "runs a command for each file (find -exec)"
		}
		if has(a, "-fprint", "-fprintf", "-fls") {
			return Medium, "writes files (find)"
		}
		return Low, ""
	},
	"curl": func(a []string) (string, string) {
		if has(a, "-o", "-O", "--output", "--remote-name", "-T", "--upload-file", "-d", "--data", "--data-binary", "-F", "--form", "-X", "--request") ||
			hasShort(a, "oOTdF") {
			return Medium, "sends data or writes a file over the network (curl)"
		}
		return Low, ""
	},
	"wget": fixed(Medium, "downloads files (wget)"),
	"ssh":  remote("connects to another host (ssh)"),
	"mosh": remote("connects to another host (mosh)"),
	"scp":  remote("copies files to or from another host (scp)"),
	"sftp": remote("connects to another host (sftp)"),
	"rsync": func(a []string) (string, string) {
		if has(a, "--delete", "--delete-after", "--delete-before", "--remove-source-files") {
			return High, "deletes files while syncing (rsync)"
		}
		return Medium, "copies files (rsync)"
	},
	"git": gitRule,
	"docker": func(a []string) (string, string) {
		s, rest := firstNonFlag(a)
		if s == "compose" {
			c, _ := firstNonFlag(rest)
			switch c {
			case "ps", "ls", "logs", "config", "images", "top", "version", "port", "events", "":
				return Low, ""
			case "down":
				if hasShort(rest, "v") || has(rest, "--volumes", "--rmi") {
					return High, "removes containers and their volumes (docker compose down -v)"
				}
				return Medium, "stops and removes containers"
			case "rm":
				return High, "removes containers"
			case "exec", "run":
				return Medium, "runs a command in a container"
			}
			return Medium, "docker compose " + c + " changes containers"
		}
		switch s {
		case "ps", "images", "logs", "inspect", "version", "info", "stats", "top", "port", "diff", "history", "events", "search", "":
			return Low, ""
		case "rm", "rmi", "prune", "kill":
			return High, "removes containers or images (docker " + s + ")"
		case "system", "volume", "network", "image", "container", "builder":
			c, _ := firstNonFlag(rest)
			if c == "ls" || c == "inspect" || c == "df" || c == "list" || c == "" {
				return Low, ""
			}
			if c == "prune" || c == "rm" {
				return High, "deletes docker data (docker " + s + " " + c + ")"
			}
			return Medium, "docker " + s + " " + c + " changes state"
		case "exec", "run", "attach":
			return Medium, "runs a command in a container"
		}
		return Medium, "docker " + s + " changes containers"
	},
	"podman": sub([]string{"ps", "images", "logs", "inspect", "version", "info"}, nil, []string{"rm", "rmi", "prune"}, "podman"),
	"kubectl": func(a []string) (string, string) {
		s, _ := firstNonFlag(a)
		switch s {
		case "get", "describe", "logs", "version", "explain", "top", "api-resources", "api-versions", "cluster-info", "config", "auth", "diff", "":
			return Low, ""
		case "delete", "drain", "replace":
			return High, "deletes or replaces cluster resources (kubectl " + s + ")"
		case "exec", "cp", "port-forward", "attach":
			return Medium, "runs a command or reaches into a pod (kubectl " + s + ")"
		}
		return Medium, "changes cluster resources (kubectl " + s + ")"
	},
	"helm":      sub([]string{"list", "ls", "status", "get", "history", "show", "search", "version", "template", "lint"}, nil, []string{"uninstall", "delete", "rollback"}, "helm"),
	"terraform": sub([]string{"plan", "show", "validate", "fmt", "version", "output", "providers", "graph", "state"}, nil, []string{"apply", "destroy", "import", "taint"}, "terraform"),
	"brew":      sub([]string{"list", "ls", "info", "search", "--version", "doctor", "config", "outdated", "deps", "uses", "leaves", "home"}, nil, nil, "brew"),
	"npm":       sub([]string{"ls", "list", "view", "info", "outdated", "--version", "-v", "help", "root", "prefix", "config", "audit", "why", "explain"}, nil, []string{"publish", "unpublish"}, "npm"),
	"yarn":      sub([]string{"list", "info", "why", "--version", "outdated"}, nil, []string{"publish"}, "yarn"),
	"pnpm":      sub([]string{"list", "ls", "why", "outdated", "--version"}, nil, []string{"publish"}, "pnpm"),
	"pip":       sub([]string{"list", "show", "freeze", "--version", "check"}, nil, nil, "pip"),
	"pip3":      sub([]string{"list", "show", "freeze", "--version", "check"}, nil, nil, "pip3"),
	"go":        sub([]string{"version", "env", "list", "doc", "vet", "help"}, nil, nil, "go"),
	"cargo":     sub([]string{"--version", "tree", "metadata", "search", "check", "clippy"}, nil, []string{"publish"}, "cargo"),
	"make": func(a []string) (string, string) {
		if hasShort(a, "n") || has(a, "--dry-run", "--just-print") {
			return Low, ""
		}
		return Medium, "runs build steps (make)"
	},
	"open": fixed(Medium, "opens files or apps"),
	"aws": func(a []string) (string, string) {
		for _, x := range a {
			if x == "rm" || x == "rb" || strings.HasPrefix(x, "delete") || strings.HasPrefix(x, "terminate") {
				return High, "deletes cloud resources (aws " + x + ")"
			}
		}
		for _, x := range a {
			if strings.HasPrefix(x, "describe") || strings.HasPrefix(x, "list") || strings.HasPrefix(x, "get") || x == "ls" {
				return Low, ""
			}
		}
		return Medium, "changes cloud resources (aws)"
	},
	"gcloud": cloudRule("gcloud"),
	"az":     cloudRule("az"),
	"history": func([]string) (string, string) {
		return Low, "shows shell history, which may contain secrets"
	},
	"printenv": func([]string) (string, string) { return Low, "prints environment variables, which may contain secrets" },
	"set":      func(a []string) (string, string) { return setRule(a) },
	"export": func(a []string) (string, string) {
		if len(a) == 0 || has(a, "-p") {
			return Low, "prints environment variables, which may contain secrets"
		}
		return Medium, "changes environment variables"
	},
	"cd":    fixed(Low, ""),
	"pushd": fixed(Low, ""), "popd": fixed(Low, ""),
	"alias": func(a []string) (string, string) {
		if len(a) == 0 {
			return Low, ""
		}
		return Medium, "defines an alias"
	},
	"unalias": fixed(Medium, "removes an alias"),
	"trap":    fixed(Medium, "changes signal handling"),
	"ulimit":  fixed(Low, ""),
	"tmux":    fixed(Medium, "controls tmux"),
	"less":    fixed(Medium, "opens an interactive program"),
	"more":    fixed(Medium, "opens an interactive program"),
	"man":     fixed(Medium, "opens an interactive program"),
	"top": func(a []string) (string, string) {
		if has(a, "-l") {
			return Low, ""
		}
		return Medium, "opens an interactive program"
	},
	"htop": fixed(Medium, "opens an interactive program"),
	"stty": func(a []string) (string, string) {
		if len(a) == 0 || has(a, "-a", "size") {
			return Low, ""
		}
		return Medium, "changes terminal settings"
	},
	"screen": fixed(Medium, "controls screen"),
	"vim":    fixed(Medium, "opens an interactive editor"),
	"vi":     fixed(Medium, "opens an interactive editor"),
	"nvim":   fixed(Medium, "opens an interactive editor"),
	"nano":   fixed(Medium, "opens an interactive editor"),
	"emacs":  fixed(Medium, "opens an interactive editor"),
	"tar": func(a []string) (string, string) {
		if hasShort(a, "xc") || has(a, "--extract", "--create") {
			return Medium, "creates or extracts archives"
		}
		return Low, ""
	},
	"unzip": func(a []string) (string, string) {
		if hasShort(a, "l") {
			return Low, ""
		}
		return Medium, "extracts archives"
	},
	"zip":  fixed(Medium, "creates archives"),
	"gzip": fixed(Medium, "compresses files"), "gunzip": fixed(Medium, "decompresses files"),
	"codesign": func(a []string) (string, string) {
		if hasShort(a, "dv") || has(a, "--verify", "--display") {
			return Low, ""
		}
		return Medium, "signs code"
	},
	"plutil": func(a []string) (string, string) {
		if has(a, "-p", "-lint", "-extract") {
			return Low, ""
		}
		return Medium, "edits property lists"
	},
	"sysctl": func(a []string) (string, string) {
		if hasShort(a, "w") {
			return High, "changes kernel settings"
		}
		for _, x := range a {
			if strings.Contains(x, "=") {
				return High, "changes kernel settings"
			}
		}
		return Low, ""
	},
	"tccutil": fixed(High, "resets privacy permissions"),
	"xattr": func(a []string) (string, string) {
		if hasShort(a, "dcw") {
			return Medium, "changes extended attributes"
		}
		return Low, ""
	},
}

func fixed(r, reason string) rule { return func([]string) (string, string) { return r, reason } }

func remote(reason string) rule {
	return func([]string) (string, string) { return Medium, reason }
}

func allFlags(a []string) bool {
	for _, x := range a {
		if !strings.HasPrefix(x, "-") {
			return false
		}
	}
	return true
}

func killRule(a []string) (string, string) {
	for _, x := range a {
		if x == "-1" || x == "1" {
			return High, "signals every process or launchd"
		}
	}
	return Medium, "stops processes"
}

func awkRule(a []string) (string, string) {
	for _, x := range a {
		if strings.Contains(x, "system(") || strings.Contains(x, "| getline") || strings.Contains(x, "print >") || strings.Contains(x, "printf >") {
			return Medium, "awk program runs commands or writes files"
		}
	}
	if has(a, "-i") {
		return Medium, "edits files in place (awk -i)"
	}
	return Low, ""
}

func setRule(a []string) (string, string) {
	if len(a) == 0 {
		return Low, "prints shell variables, which may contain secrets"
	}
	return Medium, "changes shell options"
}

func cloudRule(name string) rule {
	return func(a []string) (string, string) {
		for _, x := range a {
			if x == "delete" || x == "rm" {
				return High, "deletes cloud resources (" + name + ")"
			}
		}
		for _, x := range a {
			if x == "list" || x == "describe" || x == "show" || x == "get" || x == "version" || x == "info" {
				return Low, ""
			}
		}
		return Medium, "changes cloud resources (" + name + ")"
	}
}

func gitRule(a []string) (string, string) {
	s, rest := firstNonFlag(a)
	for len(a) > 1 && (a[0] == "-C" || a[0] == "-c") && s == a[1] {
		a = a[2:]
		s, rest = firstNonFlag(a)
	}
	switch s {
	case "status", "log", "diff", "show", "rev-parse", "ls-files", "ls-tree", "blame", "describe", "shortlog",
		"reflog", "grep", "cat-file", "remote", "config", "version", "help", "whatchanged", "count-objects", "fsck", "":
		if s == "remote" {
			c, _ := firstNonFlag(rest)
			if c != "" && c != "show" && c != "get-url" {
				return Medium, "changes git remotes"
			}
		}
		if s == "config" && !has(rest, "--get", "--list", "-l", "--get-all", "--show-origin") && len(rest) > 1 {
			return Medium, "changes git configuration"
		}
		return Low, ""
	case "branch", "tag", "stash":
		if hasShort(rest, "D") || has(rest, "--delete", "-d") && s != "stash" {
			return High, "deletes git " + s + "es"
		}
		if s == "stash" {
			c, _ := firstNonFlag(rest)
			if c == "list" || c == "show" {
				return Low, ""
			}
			if c == "drop" || c == "clear" {
				return High, "deletes stashed changes"
			}
			return Medium, "changes stashed changes"
		}
		if len(rest) == 0 || has(rest, "--list", "-l", "-a", "-r", "-v", "-vv", "--show-current") {
			return Low, ""
		}
		return Medium, "creates or changes git " + s + "es"
	case "push":
		if hasShort(rest, "f") || has(rest, "--force", "--force-with-lease", "--delete", "--mirror") {
			return High, "rewrites or deletes remote history (git push --force/--delete)"
		}
		for _, x := range rest {
			if strings.HasPrefix(x, ":") || strings.HasPrefix(x, "+") {
				return High, "rewrites or deletes remote history"
			}
		}
		return Medium, "publishes commits (git push)"
	case "reset":
		if has(rest, "--hard", "--merge", "--keep") {
			return High, "discards local changes (git reset --hard)"
		}
		return Medium, "moves the current branch"
	case "clean":
		if hasShort(rest, "fdx") || has(rest, "--force") {
			return High, "deletes untracked files (git clean)"
		}
		return Low, ""
	case "checkout", "restore", "switch":
		if has(rest, "--", ".", "-f", "--force", "--theirs", "--ours") || s == "restore" {
			return High, "may discard uncommitted changes (git " + s + ")"
		}
		return Medium, "switches branches"
	case "filter-branch", "filter-repo", "gc", "prune", "update-ref", "replace":
		return High, "rewrites or deletes git history (git " + s + ")"
	case "rebase", "merge", "cherry-pick", "revert", "am", "apply", "commit", "add", "rm", "mv", "pull", "fetch", "clone", "init", "worktree", "submodule", "notes", "bisect":
		if s == "rm" {
			return Medium, "removes files from git"
		}
		return Medium, "changes the repository (git " + s + ")"
	}
	return Medium, "git " + s + " is not known to be read-only"
}

// protectedPath reports why a path is protected, or "".
func protectedPath(p string) string {
	if p == "" {
		return ""
	}
	clean := p
	if strings.HasPrefix(clean, "~/") || clean == "~" {
		clean = "/HOME" + strings.TrimPrefix(clean, "~")
	}
	clean = path.Clean(clean)
	for _, pre := range []string{"/etc", "/System", "/usr", "/bin", "/sbin", "/Library", "/private/etc", "/var/db", "/Applications", "/opt/homebrew/bin"} {
		if clean == pre || strings.HasPrefix(clean, pre+"/") {
			return pre
		}
	}
	if clean == "/" {
		return "the root directory"
	}
	if clean == "/HOME" {
		return "your home directory"
	}
	base := path.Base(clean)
	switch base {
	case ".zshrc", ".zshenv", ".zprofile", ".zlogin", ".bashrc", ".bash_profile", ".profile", ".bash_login", ".gitconfig", "authorized_keys", "known_hosts", "sudoers":
		return "a startup or security file (" + base + ")"
	}
	for _, d := range []string{"/HOME/.ssh", "/HOME/Library/LaunchAgents", "/HOME/.gnupg", "/HOME/.aws", "/HOME/.kube", "/HOME/.config/gcloud"} {
		if clean == d || strings.HasPrefix(clean, d+"/") {
			return strings.Replace(d, "/HOME", "~", 1)
		}
	}
	return ""
}

// sensitivePath reports whether reading p would likely expose secrets.
func sensitivePath(p string) bool {
	l := strings.ToLower(p)
	base := path.Base(l)
	if strings.Contains(l, ".ssh/") && !strings.HasSuffix(base, ".pub") && base != "known_hosts" && base != "config" {
		return true
	}
	switch base {
	case ".env", ".netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials", ".pgpass", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		".zsh_history", ".bash_history", "config.json", "kubeconfig", "secrets.yml", "secrets.yaml", "master.key", "keychain-db":
		if base == "config.json" && !strings.Contains(l, ".docker/") {
			return false
		}
		return true
	}
	if strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".p12") ||
		strings.HasSuffix(base, ".pfx") || strings.HasSuffix(base, ".keychain") || strings.HasSuffix(base, ".keychain-db") {
		return true
	}
	return strings.Contains(l, ".aws/credentials") || strings.Contains(l, ".kube/config") || strings.Contains(l, ".config/gcloud") || strings.Contains(l, ".gnupg/")
}
