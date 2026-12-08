package target

import (
	"path"
	"slices"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// LMCache's server in a vLLM pod, found in a container's command line: a
// container of its own (a sidecar, native or not) or a second process in
// vLLM's container, started by the container's shell script. The snapshot
// records the server's arguments on the container that runs it (lmcache_server)
// and reads LMCache's settings from them with one reader, LMCacheServerKnobs,
// whichever container that is.

const (
	// lmcacheExecutable and lmcacheServerCommand start LMCache's server.
	lmcacheExecutable    = "lmcache"
	lmcacheServerCommand = "server"
	// vllmExecutable and vllmServeCommand start vLLM's server.
	vllmExecutable   = "vllm"
	vllmServeCommand = "serve"
	// pythonModuleFlag and vllmAPIServerModule start vLLM's OpenAI API server
	// from Python (python3 -m vllm.entrypoints.openai.api_server).
	pythonModuleFlag    = "-m"
	vllmAPIServerModule = "vllm.entrypoints.openai.api_server"
)

// lmcacheServerProcess is what the snapshot records of a container that runs
// LMCache's server, or nil. The command line is the container's command then
// its args, as Kubernetes runs them; the server is `lmcache server` in it, or a
// line of a shell script in it. The server shares vLLM's container (placement
// container) when that container also runs vLLM, and has its own otherwise.
func lmcacheServerProcess(command, args []string) *spec.LmcacheServerProcess {
	commandLine := append(slices.Clone(command), args...)
	serverArgs, found := lmcacheServerArgs(commandLine)
	if !found {
		return nil
	}
	placement := spec.KvOffloadPlacementSidecar
	if runsVLLM(commandLine) {
		placement = spec.KvOffloadPlacementContainer
	}
	return &spec.LmcacheServerProcess{Args: RedactArgs(serverArgs), Placement: placement}
}

// lmcacheServerArgs are the arguments after `lmcache server` in a command
// line: as words of their own (the container runs the server), else on a line
// of a script (`bash -c '... lmcache server <args> & ...'`).
func lmcacheServerArgs(commandLine []string) ([]string, bool) {
	if index, found := commandIndex(commandLine, lmcacheExecutable, lmcacheServerCommand); found {
		return slices.Clone(commandLine[index+2:]), true
	}
	for _, argument := range commandLine {
		if rest, found := scriptCommand(argument, named(lmcacheExecutable), lmcacheServerCommand); found {
			return shellWords(rest), true
		}
	}
	return nil, false
}

// vllmScriptCommands start vLLM's server on a script's line: its CLI, or its
// OpenAI API server's module run by Python.
var vllmScriptCommands = []scriptCommandName{
	{named(vllmExecutable), vllmServeCommand},
	{isPython, pythonModuleFlag + " " + vllmAPIServerModule},
}

// scriptCommandName names a command on a script's line: an executable and its
// subcommand, as scriptCommand finds them.
type scriptCommandName struct {
	executable func(string) bool
	subcommand string
}

// named matches an executable by its name.
func named(name string) func(string) bool {
	return func(executable string) bool { return executable == name }
}

// isPython reports whether an executable is a Python interpreter: python,
// python3 or a versioned one (python3.12), not pythonista or python-config.
func isPython(executable string) bool {
	version, found := strings.CutPrefix(executable, "python")
	return found && strings.Trim(version, "0123456789.") == ""
}

// runsVLLM reports whether a command line runs vLLM's server: it holds vLLM's
// --kv-transfer-config (as a word, or on a line of a script), `vllm serve` or
// `-m vllm.entrypoints.openai.api_server` as words, or one of
// vllmScriptCommands on a script's line.
func runsVLLM(commandLine []string) bool {
	if _, found := flagValue(commandLine, []string{kvTransferConfigFlag}); found {
		return true
	}
	if _, found := commandIndex(commandLine, vllmExecutable, vllmServeCommand); found {
		return true
	}
	if _, found := commandIndex(commandLine, pythonModuleFlag, vllmAPIServerModule); found {
		return true
	}
	return slices.ContainsFunc(commandLine, func(argument string) bool {
		_, found := scriptFlagValue(argument, kvTransferConfigFlag)
		return found || scriptRunsVLLM(argument)
	})
}

// scriptRunsVLLM reports whether one of vllmScriptCommands is at a command
// position of a script.
func scriptRunsVLLM(script string) bool {
	return slices.ContainsFunc(vllmScriptCommands, func(command scriptCommandName) bool {
		_, found := scriptCommand(script, command.executable, command.subcommand)
		return found
	})
}

// commandIndex finds an executable (by its base name, so a path matches too)
// followed by its subcommand.
func commandIndex(commandLine []string, executable, subcommand string) (int, bool) {
	for index := 0; index+1 < len(commandLine); index++ {
		if path.Base(commandLine[index]) == executable && commandLine[index+1] == subcommand {
			return index, true
		}
	}
	return 0, false
}

// scriptCommand finds an executable followed by its subcommand at a command
// position of a script (see atCommandPosition) and returns the rest of its
// line. A comment line, or the words of another command (echo "... lmcache
// server ..."), never match. The executable is matched by its base name, so a
// path matches too (/opt/bin/lmcache server).
func scriptCommand(script string, executable func(string) bool, subcommand string) (string, bool) {
	for _, line := range scriptLines(script) {
		for offset := 0; ; {
			index := strings.Index(line[offset:], subcommand)
			if index < 0 {
				break
			}
			start, end := offset+index, offset+index+len(subcommand)
			offset = end
			if end < len(line) && !strings.ContainsRune(" \t", rune(line[end])) {
				continue // lmcache serverless
			}
			before := strings.TrimRight(line[:start], " \t")
			if len(before) == start {
				continue // the subcommand ends a longer word
			}
			// The word before the subcommand is the executable.
			wordStart := strings.LastIndexAny(before, " \t;&|(") + 1
			if executable(path.Base(before[wordStart:])) && atCommandPosition(before[:wordStart]) {
				return line[end:], true
			}
		}
	}
	return "", false
}

// scriptLines are a script's lines that are not comments.
func scriptLines(script string) []string {
	return slices.DeleteFunc(strings.Split(script, "\n"), func(line string) bool {
		return strings.HasPrefix(strings.TrimLeft(line, " \t"), "#")
	})
}

// scriptFlagValue is a flag's value on a line of a script, as `--flag value`
// or `--flag=value` (shell quoting removed), whatever command the line runs.
func scriptFlagValue(script, flag string) (string, bool) {
	for _, line := range scriptLines(script) {
		for offset := 0; ; {
			index := strings.Index(line[offset:], flag)
			if index < 0 {
				break
			}
			start := offset + index
			offset = start + len(flag)
			if start > 0 && !strings.ContainsRune(" \t", rune(line[start-1])) {
				continue
			}
			if value, found := flagValue(shellWords(line[start:]), []string{flag}); found {
				return value, true
			}
		}
	}
	return "", false
}

// commandWrappers run the command that follows them: a word after one is at a
// command position too.
var commandWrappers = []string{"exec", "nohup"}

// atCommandPosition reports whether a word after this text starts a command:
// at the start of a line, after an operator (;, &, |, a subshell's opening
// parenthesis), or after exec or nohup.
func atCommandPosition(before string) bool {
	before = strings.TrimRight(before, " \t")
	if before == "" || strings.ContainsRune(";&|(", rune(before[len(before)-1])) {
		return true
	}
	words := strings.Fields(before)
	last := words[len(words)-1]
	if !slices.Contains(commandWrappers, path.Base(last)) {
		return false
	}
	return atCommandPosition(before[:len(before)-len(last)])
}

// shellWords splits one shell command into its words, as a POSIX shell would
// for plain words and quoting (single quotes, double quotes, backslashes), up
// to the first unquoted operator that ends the command (&, ;, |), a
// redirection or a comment.
// Expansions are kept as written.
func shellWords(line string) []string {
	words := []string{}
	var word strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	for index := 0; index < len(line); index++ {
		character := line[index]
		switch {
		case character == ' ' || character == '\t':
			flush()
		case strings.IndexByte("&;|", character) >= 0, character == '#' && !inWord:
			flush()
			return words
		case character == '<' || character == '>':
			// A redirection ends the arguments; a file descriptor before it is not one.
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset()
				inWord = false
			}
			flush()
			return words
		case character == '\'':
			inWord = true
			closing := strings.IndexByte(line[index+1:], '\'')
			if closing < 0 {
				closing = len(line) - index - 1
			}
			word.WriteString(line[index+1 : index+1+closing])
			index += closing + 1
		case character == '"':
			inWord = true
			for index++; index < len(line) && line[index] != '"'; index++ {
				if line[index] == '\\' && index+1 < len(line) && strings.IndexByte("\"\\$`", line[index+1]) >= 0 {
					index++
				}
				word.WriteByte(line[index])
			}
		case character == '\\' && index+1 < len(line):
			inWord = true
			index++
			word.WriteByte(line[index])
		default:
			inWord = true
			word.WriteByte(character)
		}
	}
	flush()
	return words
}

// LMCacheServerKnobs are the lmcache.<field> knobs an `lmcache server` command
// line sets, read through LMCache's catalog in the spellings
// renderLMCacheServerArgs writes and LMCache's argparse takes: --flag value or
// --flag=value, a boolean's flag or its negative, a switch's flag. A flag the
// arguments do not set is absent, since its default is LMCache's.
func LMCacheServerKnobs(args []string) Knobs {
	knobs := Knobs{}
	for name, flag := range lmcacheKnobsByName() {
		names := append([]string{flag.Flag}, flag.Aliases...)
		switch kind := knobKinds[flag.Kind]; kind {
		case knobBoolean:
			if value, found := booleanFlagValue(args, names, flag.NegativeFlags); found {
				knobs[name] = value
			}
		case knobSwitch:
			if slices.ContainsFunc(args, func(argument string) bool { return slices.Contains(names, argument) }) {
				knobs[name] = true
			}
		default:
			if text, found := flagValue(args, names); found {
				if value, ok := parseKnobValue(text, kind); ok {
					knobs[name] = value
				}
			}
		}
	}
	return knobs
}
