package remote

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ConfigHosts returns the hosts the user's ssh configuration names, in
// its order: those of ~/.ssh/config and of the files it includes. A
// pattern, which names no one host, is left out, and a file that can't
// be read has none.
func ConfigHosts() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	dir := filepath.Join(home, ".ssh")
	read := func(name string) string {
		data, _ := os.ReadFile(name)
		return string(data)
	}
	return configHosts(read(filepath.Join(dir, "config")), func(pattern string) []string {
		if rest, ok := strings.CutPrefix(pattern, "~/"); ok {
			pattern = filepath.Join(home, rest)
		} else if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(dir, pattern)
		}
		files, _ := filepath.Glob(pattern)
		texts := make([]string, len(files))
		for i, f := range files {
			texts[i] = read(f)
		}
		return texts
	})
}

// configHosts returns the hosts config, the text of an ssh configuration,
// names, each once. include returns the texts of the files matching the
// pattern of an Include; what those include in turn is left out.
func configHosts(config string, include func(pattern string) []string) []string {
	var hosts []string
	for line := range strings.Lines(config) {
		// A keyword, in any case, and its arguments, after spaces or a "=".
		line = strings.TrimSpace(line)
		i := strings.IndexAny(line, " \t=")
		if i < 0 || line[0] == '#' {
			continue
		}
		args := configArgs(strings.TrimPrefix(strings.TrimLeft(line[i:], " \t"), "="))
		switch strings.ToLower(line[:i]) {
		case "host":
			for _, h := range args {
				if !strings.ContainsAny(h, "*?!") && !slices.Contains(hosts, h) {
					hosts = append(hosts, h)
				}
			}
		case "include":
			if include == nil {
				continue
			}
			for _, pattern := range args {
				for _, text := range include(pattern) {
					for _, h := range configHosts(text, nil) {
						if !slices.Contains(hosts, h) {
							hosts = append(hosts, h)
						}
					}
				}
			}
		}
	}
	return hosts
}

// configArgs splits the arguments of a line of an ssh configuration,
// which double quotes may hold, up to a comment.
func configArgs(s string) []string {
	var args []string
	for {
		s = strings.TrimLeft(s, " \t")
		if s == "" || s[0] == '#' {
			return args
		}
		var arg string
		if s[0] == '"' {
			arg, s, _ = strings.Cut(s[1:], `"`)
		} else if i := strings.IndexAny(s, " \t"); i >= 0 {
			arg, s = s[:i], s[i:]
		} else {
			arg, s = s, ""
		}
		if arg != "" {
			args = append(args, arg)
		}
	}
}
