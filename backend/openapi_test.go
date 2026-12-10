package main

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	planOperation = regexp.MustCompile("^\\| (GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|TRACE) ([^ `]+)")
	specPath      = regexp.MustCompile(`^  ["']?(/[^"']+)["']?:\s*$`)
	specMethod    = regexp.MustCompile(`^    ["']?(get|post|put|patch|delete|head|options|trace)["']?:\s*$`)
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

var routeParameter = regexp.MustCompile(`\{[^}/.]+\}`)

func TestOpenAPIMatchesHandler(t *testing.T) {
	spec := operationSet(readOperations(t, "../_docs/openapi.yaml", false))
	routes := operationSet(readHandlerOperations(t))
	for _, operation := range sortedContractKeys(routes) {
		if !spec[operation] {
			t.Errorf("registered route missing from OpenAPI: %s", operation)
		}
	}
	for _, operation := range sortedContractKeys(spec) {
		if !routes[operation] {
			t.Errorf("OpenAPI operation missing from Handler: %s", operation)
		}
	}
}

func operationSet(operations []string) map[string]bool {
	result := make(map[string]bool, len(operations))
	for _, operation := range operations {
		// Ignore parameter names but keep the actual URL prefix and wildcard type.
		result[routeParameter.ReplaceAllString(operation, "{}")] = true
	}
	return result
}

func sortedContractKeys(operations map[string]bool) []string {
	keys := make([]string, 0, len(operations))
	for key := range operations {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func readHandlerOperations(t *testing.T) []string {
	t.Helper()
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "server.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if ok && fn.Recv != nil && fn.Name.Name == "Handler" && fn.Body != nil {
			return handlerPatterns(t, fn.Body, files)
		}
	}
	t.Fatal("server.go: Handler method not found")
	return nil
}

func handlerPatterns(t *testing.T, body *ast.BlockStmt, files *token.FileSet) []string {
	t.Helper()
	var patterns []string
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || !isMuxRegistration(call) {
			return true
		}
		pattern := muxPattern(t, call, files)
		// Static fallback and API 404 catch-all are not API operations.
		// ServeMux's implicit HEAD handling for GET does not register a route.
		if pattern != "/" && pattern != "/api/" {
			patterns = append(patterns, pattern)
		}
		return true
	})
	return patterns
}

func isMuxRegistration(call *ast.CallExpr) bool {
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (method.Sel.Name != "HandleFunc" && method.Sel.Name != "Handle") {
		return false
	}
	receiver, ok := method.X.(*ast.Ident)
	return ok && receiver.Name == "mux"
}

func muxPattern(t *testing.T, call *ast.CallExpr, files *token.FileSet) string {
	t.Helper()
	if len(call.Args) == 0 {
		t.Fatalf("%s: mux registration lacks a route pattern", files.Position(call.Pos()))
	}
	pattern, ok := call.Args[0].(*ast.BasicLit)
	if !ok || pattern.Kind != token.STRING {
		t.Fatalf("%s: mux route must be a string literal to check OpenAPI coverage", files.Position(call.Pos()))
	}
	value, err := strconv.Unquote(pattern.Value)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
