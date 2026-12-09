package main

import (
	"bufio"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	planOperation = regexp.MustCompile("^\\| (GET|POST|PUT|PATCH|DELETE) ([^ `]+)")
	specPath      = regexp.MustCompile(`^  "(/[^"]+)":$`)
	specMethod    = regexp.MustCompile(`^    "(get|post|put|patch|delete)":$`)
)

func TestOpenAPIMatchesPlan(t *testing.T) {
	plan := readOperations(t, "../_docs/plan.md", true)
	spec := readOperations(t, "../_docs/openapi.yaml", false)

	if strings.Join(plan, "\n") != strings.Join(spec, "\n") {
		t.Fatalf("plan.md and openapi.yaml operations differ\nplan:\n%s\n\nopenapi:\n%s", strings.Join(plan, "\n"), strings.Join(spec, "\n"))
	}
}

func readOperations(t *testing.T, path string, plan bool) []string {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	var operations []string
	var currentPath string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if plan {
			match := planOperation.FindStringSubmatch(line)
			if match != nil {
				operations = append(operations, match[1]+" "+match[2])
			}
			continue
		}

		if match := specPath.FindStringSubmatch(line); match != nil {
			currentPath = match[1]
			continue
		}
		if match := specMethod.FindStringSubmatch(line); match != nil && currentPath != "" {
			operations = append(operations, strings.ToUpper(match[1])+" "+currentPath)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(operations) == 0 {
		t.Fatalf("no API operations found in %s", path)
	}

	sort.Strings(operations)
	return operations
}
