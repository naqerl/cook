package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"
)

//go:embed errorRegexps.json
var errorRegexps []byte

var (
	fzfAvailable  bool
	targetPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+:`)
)

// ============================================================================
// Type Definitions
// ============================================================================

// ErrorRegexp represents a single error pattern with its capture group positions
type ErrorRegexp struct {
	Title   string  `json:"title"`
	Regexp  *Regexp `json:"regexp"`
	Path    int     `json:"path"`
	Line    int     `json:"line"`
	Col     int     `json:"col"`
	Message int     `json:"message"`
}

// Regexp wraps regexp.Regexp to provide custom JSON marshaling
type Regexp struct {
	*regexp.Regexp
}

// UnmarshalText unmarshals json into a regexp.Regexp
func (r *Regexp) UnmarshalText(b []byte) error {
	regex, err := regexp.Compile(string(b))
	if err != nil {
		return err
	}
	r.Regexp = regex
	return nil
}

// MarshalText marshals regexp.Regexp as string
func (r *Regexp) MarshalText() ([]byte, error) {
	if r.Regexp != nil {
		return []byte(r.Regexp.String()), nil
	}
	return nil, nil
}

// ProcessResult holds the command and a reader for its output
type ProcessResult struct {
	Cmd    *exec.Cmd
	Output io.Reader
	Defer  func()
}

// ============================================================================
// Initialization
// ============================================================================

// init checks if fzf is installed and sets the fzfAvailable flag
func init() {
	if _, err := exec.Command("fzf", "--version").Output(); err == nil {
		fzfAvailable = true
	}
}

// ============================================================================
// Main Entry Point
// ============================================================================

func main() {
	regexps, err := loadErrorRegexps()
	if err != nil {
		log.Fatalf("failed to load error regexps: %v", err)
	}

	makefilePath, err := findMakefile()
	if err != nil {
		log.Fatalf("failed to find Makefile: %v", err)
	}

	targets, err := extractTargets(makefilePath)
	if err != nil {
		log.Fatalf("failed to extract targets: %v", err)
	}

	target, err := selectTarget(targets)
	if err != nil {
		log.Fatalf("failed to select target: %v", err)
	}

	if err := executeTarget(target, regexps); err != nil {
		log.Fatalf("failed to execute target: %v", err)
	}
}

// ============================================================================
// Workflow Functions
// ============================================================================

// loadErrorRegexps loads and parses error regex patterns from embedded JSON
func loadErrorRegexps() ([]ErrorRegexp, error) {
	var regexps []ErrorRegexp
	if err := json.Unmarshal(errorRegexps, &regexps); err != nil {
		return nil, fmt.Errorf("could not unmarshal error regexps: %w", err)
	}
	slog.Info("loaded error regexps", "count", len(regexps))
	return regexps, nil
}

// findMakefile locates the first Makefile in the git repository
func findMakefile() (string, error) {
	makefiles, err := FindMakefiles()
	if err != nil {
		return "", fmt.Errorf("failed to find Makefiles: %w", err)
	}
	if len(makefiles) == 0 {
		return "", fmt.Errorf("no Makefiles found in repository")
	}
	slog.Info("found Makefiles", "paths", makefiles)
	return makefiles[0], nil
}

// extractTargets reads and parses targets from the Makefile
func extractTargets(makefilePath string) ([]string, error) {
	makefileBytes, err := os.ReadFile(makefilePath)
	if err != nil {
		return nil, fmt.Errorf("could not read Makefile: %w", err)
	}

	targets, err := ParseMakefile(string(makefileBytes))
	if err != nil {
		return nil, fmt.Errorf("could not parse Makefile targets: %w", err)
	}
	
	if len(targets) == 0 {
		return nil, fmt.Errorf("no targets found in Makefile")
	}
	
	slog.Info("parsed Makefile targets", "count", len(targets), "targets", targets)
	return targets, nil
}

// selectTarget prompts the user to choose a target
func selectTarget(targets []string) (string, error) {
	target, err := selectItem(targets)
	if err != nil {
		return "", fmt.Errorf("could not select target: %w", err)
	}
	slog.Info("selected target", "value", target)
	return target, nil
}

// executeTarget runs the make command with the selected target
func executeTarget(target string, regexps []ErrorRegexp) error {
	result, err := Execute("make", target)
	if err != nil {
		return fmt.Errorf("could not execute command: %w", err)
	}
	defer result.Defer()

	// Monitor output for error patterns
	go MonitorForErrors(result.Output, regexps)

	// Wait for the command to finish
	if err := result.Cmd.Wait(); err != nil {
		return fmt.Errorf("command failed: %w", err)
	}
	
	return nil
}

// ============================================================================
// Command Execution
// ============================================================================

// Execute starts a command with a PTY and returns the command object and output reader
func Execute(program string, args ...string) (*ProcessResult, error) {
	cmd := exec.Command(program, args...)

	// Start the command with a PTY
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("failed to start PTY: %w", err)
	}

	// Set up terminal resize handling
	if err := setupTerminalResize(ptmx); err != nil {
		ptmx.Close()
		return nil, err
	}

	// Set stdin in raw mode for special key passthrough
	oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		ptmx.Close()
		return nil, fmt.Errorf("failed to set raw mode: %w", err)
	}

	// Copy stdin to PTY and PTY to stdout
	go io.Copy(ptmx, os.Stdin)
	
	// Create a tee reader for monitoring
	teeReader := io.TeeReader(ptmx, os.Stdout)

	deferFunc := func() {
		term.Restore(int(os.Stdin.Fd()), oldState)
		ptmx.Close()
	}

	return &ProcessResult{
		Cmd:    cmd,
		Output: teeReader,
		Defer:  deferFunc,
	}, nil
}

// setupTerminalResize handles terminal resize signals
func setupTerminalResize(ptmx *os.File) error {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	go func() {
		for range ch {
			if err := pty.InheritSize(os.Stdin, ptmx); err != nil {
				slog.Error("error resizing PTY", "error", err)
			}
		}
	}()
	ch <- syscall.SIGWINCH // Initial resize
	return nil
}

// ============================================================================
// Error Monitoring
// ============================================================================

// MonitorForErrors reads lines from the reader and checks them against error patterns
func MonitorForErrors(reader io.Reader, regexps []ErrorRegexp) {
	scanner := bufio.NewScanner(reader)

	for scanner.Scan() {
		line := scanner.Text()
		checkLineForErrors(line, regexps)
	}

	if err := scanner.Err(); err != nil && err != io.EOF {
		if !strings.Contains(err.Error(), "input/output error") {
			slog.Error("error reading output", "error", err)
		}
	}
}

// checkLineForErrors checks a single line against all error patterns
func checkLineForErrors(line string, regexps []ErrorRegexp) {
	for _, errRegex := range regexps {
		if matches := errRegex.Regexp.FindStringSubmatch(line); matches != nil {
			logError(errRegex, matches)
		}
	}
}

// logError logs the matched error with extracted information
func logError(errRegex ErrorRegexp, matches []string) {
	attrs := []any{"pattern", errRegex.Title}

	if errRegex.Path > 0 && errRegex.Path < len(matches) {
		attrs = append(attrs, "path", matches[errRegex.Path])
	}

	if errRegex.Line > 0 && errRegex.Line < len(matches) {
		attrs = append(attrs, "line", matches[errRegex.Line])
	}

	if errRegex.Col > 0 && errRegex.Col < len(matches) {
		attrs = append(attrs, "col", matches[errRegex.Col])
	}

	if errRegex.Message > 0 && errRegex.Message < len(matches) {
		attrs = append(attrs, "message", matches[errRegex.Message])
	}

	slog.Info("error pattern detected", attrs...)
}

// ============================================================================
// Makefile Operations
// ============================================================================

// FindMakefiles searches for all Makefiles in the git repository
func FindMakefiles() ([]string, error) {
	cmd := exec.Command("git", "ls-files")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to execute git ls-files: %w", err)
	}

	var makefiles []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && strings.HasSuffix(strings.ToLower(line), "makefile") {
			makefiles = append(makefiles, line)
		}
	}

	return makefiles, nil
}

// ParseMakefile extracts all targets from Makefile contents
func ParseMakefile(contents string) ([]string, error) {
	var targets []string

	scanner := bufio.NewScanner(strings.NewReader(contents))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Check if the line matches the pattern for a target
		if targetPattern.MatchString(line) {
			target := strings.Split(line, ":")[0]
			target = strings.TrimSpace(target)
			targets = append(targets, target)
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading Makefile content: %w", err)
	}

	return targets, nil
}

// ============================================================================
// User Selection
// ============================================================================

// selectItem provides a way to select an item from a list of strings
func selectItem(options []string) (string, error) {
	if len(options) == 0 {
		return "", fmt.Errorf("no options available")
	}

	if len(options) == 1 {
		slog.Info("only one option available, auto-selecting", "option", options[0])
		return options[0], nil
	}

	slog.Info("selecting item", "count", len(options))
	
	if fzfAvailable {
		return selectUsingFzf(options)
	}

	return selectUsingInput(options)
}

// selectUsingFzf uses fzf for interactive selection
func selectUsingFzf(options []string) (string, error) {
	optionsStr := strings.Join(options, "\n")

	cmd := exec.Command("fzf", "--height=40%", "--ansi", "--preview", "echo {1}")
	cmd.Stdin = strings.NewReader(optionsStr)
	cmd.Stderr = os.Stderr // Show fzf interface

	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("fzf selection failed: %w", err)
	}

	selected := strings.TrimSpace(string(output))
	if selected == "" {
		return "", fmt.Errorf("no selection made")
	}

	return selected, nil
}

// selectUsingInput provides a basic numbered selection
func selectUsingInput(options []string) (string, error) {
	fmt.Println("\nPlease select an option:")
	for i, option := range options {
		fmt.Printf("  %d. %s\n", i+1, option)
	}

	reader := bufio.NewReader(os.Stdin)
	fmt.Print("\nEnter the number of your selection: ")

	input, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("error reading input: %w", err)
	}
	input = strings.TrimSpace(input)

	var choice int
	if _, err := fmt.Sscanf(input, "%d", &choice); err != nil {
		return "", fmt.Errorf("invalid input: must be a number")
	}

	if choice < 1 || choice > len(options) {
		return "", fmt.Errorf("invalid selection: must be between 1 and %d", len(options))
	}

	return options[choice-1], nil
}
