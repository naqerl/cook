package main

import (
	"bufio"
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

var fzfAvailable bool

// init function checks if fzf is installed and sets the fzfAvailable flag.
func init() {
	// Try to execute 'fzf --version' to check if fzf is available in the system
	_, err := exec.Command("fzf", "--version").Output()
	if err == nil {
		fzfAvailable = true
	} else {
		fzfAvailable = false
	}
}

func main() {
	makefiles, err := FindMakefiles()
	if err != nil {
		log.Fatalf("failed to find Makefiles")
	}
	if len(makefiles) == 0 {
		log.Fatalf("no Makefiles were found")
	}
	slog.Info("Found makefiles", "paths", makefiles)

	makefileBytes, err := os.ReadFile(makefiles[0])
	if err != nil {
		log.Fatalf("could not read Makefile")
	}

	targets, err := ParseMakefile(string(makefileBytes))
	if err != nil {
		log.Fatalf("could not parse Makefile's targets")
	}
	slog.Info("parsed Makefile's targets", "targets", targets)

	target, err := selectItem(targets)
	if err != nil {
		log.Fatalf("could not select target")
	}
	slog.Info("selected target", "value", target)

	Execute("make", target)
}

func Execute(program string, args ...string) error {
	cmd := exec.Command(program, args...)

	// Start the command with a PTY
	ptmx, err := pty.Start(cmd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to start PTY: %v\n", err)
		os.Exit(1)
	}
	defer ptmx.Close()

	// Handle terminal resize signals
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	go func() {
		for range ch {
			if err := pty.InheritSize(os.Stdin, ptmx); err != nil {
				fmt.Fprintf(os.Stderr, "Error resizing PTY: %v\n", err)
			}
		}
	}()
	ch <- syscall.SIGWINCH // Initial resize

	// Set stdin in raw mode so we can pass through special keys
	oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to set raw mode: %v\n", err)
		os.Exit(1)
	}
	defer term.Restore(int(os.Stdin.Fd()), oldState)

	// Copy stdin to PTY and PTY to stdout
	go func() {
		io.Copy(ptmx, os.Stdin)
	}()
	io.Copy(os.Stdout, ptmx)

	// Wait for command to finish
	cmd.Wait()

	return nil
}

func FindMakefiles() ([]string, error) {
	cmd := exec.Command("git", "ls-files")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to execute git ls-files: %w", err)
	}

	var makefiles []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.HasSuffix(strings.ToLower(line), "makefile") {
			makefiles = append(makefiles, line)
		}
	}

	return makefiles, nil
}

var targetPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+:`)

func ParseMakefile(contents string) ([]string, error) {
	var targets []string

	// Read through the lines of the Makefile content
	scanner := bufio.NewScanner(strings.NewReader(contents))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and lines starting with comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Check if the line matches the pattern for a target
		if targetPattern.MatchString(line) {
			// Extract the target name (before the colon)
			target := strings.Split(line, ":")[0]
			targets = append(targets, target)
		}
	}

	// Check for any scanning error
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading Makefile content: %v", err)
	}

	return targets, nil
}

// selectItem provides a way to select an item from a list of strings.
func selectItem(options []string) (string, error) {
	slog.Info("selecting item", "options", options)
	// If fzf is available, use fzf for selection
	if fzfAvailable {
		return selectUsingFzf(options)
	}

	// If fzf is not available, fall back to a simple numeric selection
	return selectUsingInput(options)
}

func selectUsingFzf(options []string) (string, error) {
	// Join the options into a single string with each option on a new line
	optionsStr := strings.Join(options, "\n")

	// Use fzf to allow the user to select an option
	cmd := exec.Command("fzf", "--height=40%", "--ansi", "--preview", "echo {1}")
	cmd.Stdin = strings.NewReader(optionsStr)

	// Get the output from fzf (selected option)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("fzf failed: %v", err)
	}

	// Return the selected option
	selected := strings.TrimSpace(string(output))
	if selected == "" {
		return "", fmt.Errorf("no selection made")
	}

	return selected, nil
}

// selectUsingInput provides a basic selection by asking for user input
func selectUsingInput(options []string) (string, error) {
	fmt.Println("Please select an option:")

	// Print options with numbers
	for i, option := range options {
		fmt.Printf("%d. %s\n", i+1, option)
	}

	// Read user input
	reader := bufio.NewReader(os.Stdin)
	fmt.Print("Enter the number of your selection: ")

	// Get the input and trim any surrounding whitespace
	input, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("error reading input: %v", err)
	}
	input = strings.TrimSpace(input)

	// Convert input to an integer
	var choice int
	fmt.Sscanf(input, "%d", &choice)

	// Validate the input
	if choice < 1 || choice > len(options) {
		return "", fmt.Errorf("invalid selection")
	}

	return options[choice-1], nil
}
