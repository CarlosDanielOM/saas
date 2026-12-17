package main

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func check(tree fstest.MapFS) (bool, string) {
	var out bytes.Buffer
	ok := scan(tree, &out)
	return ok, out.String()
}

func TestReject(t *testing.T) {
	for _, tt := range []struct{ name, src, why string }{
		{"main.go", "package x\n// \xff", "invalid UTF-8"},
		{"worker_test.go", "package x\n// \xff", "invalid UTF-8"},
		{"internal/queue.lua", "-- \xff", "invalid UTF-8"},
		{"internal/broken.go", "package x\nfunc broken(", "Go syntax"},
		{"cmd/run.mjs", "export default 1", "JavaScript/TypeScript source"},
		{"internal/run.ts", "", "JavaScript/TypeScript source"},
		{"xx.go", `package p; import _ "github.com/dop251/goja"`, "JavaScript runtime import"},
		{"xx.go", `package p; import _ "syscall/js"`, "JavaScript runtime import"},
		{"xx.go", `package p; import e "os/exec"; func f(){ const bin="/usr/bin/no"+"de"; e.CommandContext(ctx,bin,"-e","1") }`, "subprocess"},
		{"xx.go", `package p; import . "os/exec"; func f(){Command("sh","-c","cd /tmp && npx tsx worker.ts")}`, "subprocess"},
		{"xx.go", `package p; import "os"; func f(){os.StartProcess("/bin/deno",args,nil)}`, "subprocess"},
		{"xx.go", `package p; import "os/exec"; func f(){cmd:="nodejs";exec.Command(cmd,"-e","1")}`, "subprocess"},
		{"xx.go", `package p; import "os/exec"; var cmd=exec.Cmd{Path:"/bin/node"}`, "subprocess"},
		{"xx.go", `package p; import "os/exec"; func f(){exec.Command("/usr/bin/env","bun","-e","1")}`, "subprocess"},
		{"xx.go", "package p\n//go:embed helper.js\nvar helper string", "embedded JavaScript"},
		{"xx.go", `package p; func f(){vm.RunString(body)}`, "execution API"},
		{"xx.go", `package p; func f(){js.RunScript(body)}`, "execution API"},
		{"xx.go", `package p; var m=bson.M{"$function":body}`, "MongoDB JavaScript"},
		{"xx.go", `package p; import u "unicode/utf16"`, "UTF-16 import"},
		{"xx.go", `package p; func utf_16len(s string) int {return len(s)}`, "UTF-16 identifier"},
		{"xx.go", `package p; func size(s string)int{n:=0;for _,r:=range s{n++;if r>0xFFFF{n++}};return n}`, "code unit arithmetic"},
		{"xx.go", `package p; func size(s string)int{n:=0;for _,r:=range s{n++;if r>=65536{n++}};return n}`, "code unit arithmetic"},
		{"xx.go", `package p; func high(r rune) rune {return 0xD800 + (r >> 10)}`, "code unit arithmetic"},
	} {
		t.Run(tt.why, func(t *testing.T) {
			ok, out := check(fstest.MapFS{tt.name: {Data: []byte(tt.src)}})
			if ok || !strings.Contains(out, "ERROR "+tt.name+":") || !strings.Contains(out, tt.why) {
				t.Fatalf("expected %s for %s, got %s", tt.why, tt.name, out)
			}
		})
	}
}

func TestNativeAndFixtures(t *testing.T) {
	ok, out := check(fstest.MapFS{
		"cmd/cron/main.go": {Data: []byte(`package main
import "os/exec"
// JavaScript used UTF-16. Keep native runes here.
func main(){
	for _,r:=range "🎮" {println(r)}
	exec.CommandContext(ctx, "/app/cron","--worker=node")
	exec.Command("ffmpeg", "-i", "video.ts")
	exec.Command("ffprobe","node")
	exec.Command("yt-dlp","https://example.test/node.js")
	exec.Command(spec.Name, spec.Args...)
	client.Eval(ctx,lua,keys)
	redis.RunScript(ctx,lua,keys)
	if port > 65535 {panic("port")}
}`)},
		"checks/cases/f.go":    {Data: []byte(`package main; var fixture="exec.Command(\"node\")"; func stub() {}`)},
		"internal/job_test.go": {Data: []byte(`package job; func TestUTF16(t *testing.T){ t.Log("$where","TODO","node") }`)},
		"scripts/build.js":     {}, "checks/example.ts": {}, "testdata/sample.js": {}, "vendor/bad.go": {},
	})
	if !ok || strings.Contains(out, "REVIEW") || !strings.Contains(out, "3 Go files") {
		t.Fatal(out)
	}
}

func TestAdvisoryAndStable(t *testing.T) {
	const body = `(x int) int {
		sum := 0
		for i:=0; i<x; i++ { if i%2==0 {sum+=i} }
		return sum
	}`
	tree := fstest.MapFS{
		"a.go": {Data: []byte("package p\nfunc first" + body + "\n// TODO implement\nfunc incomplete() error {return nil}")},
		"b.go": {Data: []byte("package p\nfunc second" + strings.Replace(body, "sum :=", "/* copy */ sum   :=", 1) + "\nfunc pending(){panic(\"placeholder\")}")},
	}
	ok, out := check(tree)
	again, out2 := check(tree)
	if !ok || !again || out != out2 {
		t.Fatalf("%s vs %s", out, out2)
	}
	for _, want := range []string{"REVIEW a.go:", "possible stub incomplete", "duplicate body second matches a.go:2 first", "implementation marker"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}

func TestIncompleteScanFails(t *testing.T) {
	for _, tree := range []fstest.MapFS{
		{},
		{"oversize.go": {Data: make([]byte, maxFile+1)}},
		{"link.go": {Mode: fs.ModeSymlink, Data: []byte("outside.go")}},
	} {
		if ok, out := check(tree); ok || !strings.Contains(out, "ERROR") {
			t.Fatal(out)
		}
	}
}
