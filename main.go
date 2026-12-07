// DBX — a database manager for MySQL/MariaDB, PostgreSQL and SQLite that can
// reach a server directly, over SSH, or through a single PHP file on a web host.
//
//	dbx [file.sql | db.sqlite …]
//	                    open the desktop window (SQL files in the editor,
//	                    SQLite files as a connection in the tree)
//	dbx serve [-port N] [-open=false]
//	                    run in the browser instead (loopback only)
//	dbx tunnel [-key K] write tunnel.php to stdout
//	dbx version
package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"dbx/internal/app"
	"dbx/internal/db"
	"dbx/internal/store"
	"dbx/tunnel"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var dist embed.FS

//go:embed assets/icon.png
var iconPNG []byte

func ui() fs.FS {
	sub, err := fs.Sub(dist, "frontend/dist")
	if err != nil {
		die(err)
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		die(errors.New("ยังไม่ได้ build หน้าจอ — รัน `make` (หรือ `cd frontend && npm install && npm run build`) ก่อน"))
	}
	return sub
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "dbx:", err)
	os.Exit(1)
}

func openStore() *store.Store {
	dir, err := store.Dir()
	if err != nil {
		die(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		die(err)
	}
	return st
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			serve(os.Args[2:])
			return
		case "tunnel":
			writeTunnel(os.Args[2:])
			return
		case "version", "-v", "--version":
			fmt.Println("dbx", app.Version)
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}
	desktop(os.Args[1:])
}

func usage() {
	fmt.Print(`DBX ` + app.Version + ` — จัดการฐานข้อมูล MySQL/MariaDB, PostgreSQL, SQLite

  dbx                    เปิดหน้าต่างโปรแกรม
  dbx ไฟล์.sql …         เปิดไฟล์ SQL ในตัวแก้ (ถ้าโปรแกรมเปิดอยู่แล้ว จะเปิดในหน้าต่างเดิม)
  dbx ไฟล์.sqlite …      เปิดไฟล์ SQLite เป็นการเชื่อมต่อในรายการทางซ้าย
  dbx serve [ไฟล์.sql …]  ใช้งานผ่านเบราว์เซอร์แทน (ฟังเฉพาะ 127.0.0.1)
      -port N            พอร์ต (ค่าเริ่มต้น 0 = สุ่ม)
      -open=false        ไม่ต้องเปิดเบราว์เซอร์ให้
  dbx tunnel -help       ตัวเลือกสร้าง tunnel (ค่าเริ่มต้น: อ่านอย่างเดียว อายุ 1 วัน)
      -key K             กุญแจ (ไม่ใส่ = สร้างใหม่และแสดงไว้ที่ stderr)
      -readonly          ให้ tunnel รันได้แค่คำสั่งอ่าน
      -site              ใช้ค่าเชื่อมต่อฐานข้อมูลของเว็บ (Kotchasan/WordPress/Laravel)
      -database D        ผูกกับฐานข้อมูลนี้ (ไม่ใส่ = ทุกฐานที่ผู้ใช้มีสิทธิ์)
      -no-expiry         ไม่มีวันหมดอายุ (ยกเลิกได้ด้วยการลบไฟล์หรือเปลี่ยนกุญแจ)
  dbx version

ที่เก็บการตั้งค่า: $DBX_HOME หรือ ~/.config/dbx
`)
}

// ---- desktop window ----

type wailsDialogs struct{ ctx context.Context }

func filters(list []app.Filter) []runtime.FileFilter {
	out := make([]runtime.FileFilter, 0, len(list)+1)
	for _, f := range list {
		out = append(out, runtime.FileFilter{DisplayName: f.Name + " (" + f.Pattern + ")", Pattern: f.Pattern})
	}
	if len(out) > 0 {
		out = append(out, runtime.FileFilter{DisplayName: "ทุกไฟล์", Pattern: "*"})
	}
	return out
}

func (w wailsDialogs) SaveFile(title, defaultName string, f []app.Filter) (string, error) {
	home, _ := os.UserHomeDir()
	return runtime.SaveFileDialog(w.ctx, runtime.SaveDialogOptions{Title: title, DefaultFilename: defaultName, DefaultDirectory: home, Filters: filters(f), CanCreateDirectories: true})
}

func (w wailsDialogs) OpenFile(title string, f []app.Filter) (string, error) {
	return runtime.OpenFileDialog(w.ctx, runtime.OpenDialogOptions{Title: title, Filters: filters(f)})
}

// instanceID ties the single-instance lock to the configuration folder, so a
// second DBX with its own DBX_HOME (tests, a portable copy) runs on its own.
func instanceID() string {
	dir, _ := store.Dir()
	sum := sha256.Sum256([]byte(dir))
	return "dbx-" + hex.EncodeToString(sum[:6])
}

func desktop(files []string) {
	assets := ui()
	a := app.New(openStore(), nil, "desktop")
	wd, _ := os.Getwd()
	app.QueueFiles(a, files, wd)
	var winCtx context.Context
	err := wails.Run(&options.App{
		Title:            "DBX",
		Width:            1320,
		Height:           840,
		MinWidth:         900,
		MinHeight:        560,
		BackgroundColour: &options.RGBA{R: 255, G: 255, B: 255, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets},
		OnStartup: func(ctx context.Context) {
			winCtx = ctx
			app.SetDialogs(a, wailsDialogs{ctx})
			app.SetNotify(a, func(event string) { runtime.EventsEmit(ctx, event) })
			app.SetQuit(a, func() { runtime.Quit(ctx) })
			// Files dropped on the window open in the editor.
			runtime.OnFileDrop(ctx, func(_, _ int, paths []string) { app.QueueFiles(a, paths, "") })
		},
		OnBeforeClose: func(context.Context) bool { return app.BeforeClose(a) },
		OnShutdown:    func(context.Context) { app.Shutdown(a) },
		Bind:          []any{a},
		// "Open With DBX" on a running DBX opens the file in the same window.
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: instanceID(),
			OnSecondInstanceLaunch: func(d options.SecondInstanceData) {
				if winCtx == nil {
					return
				}
				app.QueueFiles(a, d.Args, d.WorkingDirectory)
				runtime.WindowUnminimise(winCtx)
				runtime.WindowShow(winCtx)
			},
		},
		DragAndDrop: &options.DragAndDrop{EnableFileDrop: true, DisableWebViewDrop: true},
		Linux: &linux.Options{
			Icon:             iconPNG,
			ProgramName:      "dbx",
			WebviewGpuPolicy: linux.WebviewGpuPolicyOnDemand,
		},
	})
	if err != nil {
		die(err)
	}
}

// ---- browser mode ----

func serve(args []string) {
	fl := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fl.Int("port", 0, "port (0 = any free port)")
	open := fl.Bool("open", true, "open the browser")
	fl.Parse(args)

	assets := ui()
	a := app.New(openStore(), app.BrowserDialogs{}, "browser")
	wd, _ := os.Getwd()
	app.QueueFiles(a, fl.Args(), wd)
	token := app.NewToken()
	ln, err := app.Listen(*port)
	if err != nil {
		die(err)
	}
	url := fmt.Sprintf("http://%s/#token=%s", ln.Addr(), token)
	fmt.Println("DBX ทำงานที่", url)
	fmt.Println("ลิงก์นี้มีรหัสผ่านของรอบนี้อยู่ในตัว อย่าส่งต่อให้ผู้อื่น · กด Ctrl+C เพื่อปิด")
	if *open {
		if p, err := exec.LookPath("xdg-open"); err == nil {
			exec.Command(p, url).Start()
		}
	}
	srv := &http.Server{Handler: app.RPCHandler(a, assets, token), ReadHeaderTimeout: 10 * time.Second}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		die(err)
	}
	app.Shutdown(a)
}

// ---- tunnel.php from the command line ----

func writeTunnel(args []string) {
	fl := flag.NewFlagSet("tunnel", flag.ExitOnError)
	key := fl.String("key", "", "tunnel key (empty = generate)")
	ro := fl.Bool("readonly", true, "read-only tunnel")
	site := fl.Bool("site", false, "use the web site's own database settings")
	out := fl.String("o", "", "write to this file instead of stdout")
	days := fl.Int("days", 1, "validity in days (1-90)")
	never := fl.Bool("no-expiry", false, "never expire (delete the file or change the key to revoke it)")
	ips := fl.String("allow-ips", "", "comma-separated IP addresses or CIDRs")
	external := fl.Bool("external-key", false, "load DBX_TUNNEL_KEY from the PHP environment")
	client := fl.Bool("client-target", false, "allow client-selected database targets")
	driver := fl.String("driver", "mysql", "mysql, pgsql or sqlite")
	host := fl.String("host", "localhost", "database host")
	port := fl.Int("port", 0, "database port")
	user := fl.String("user", "", "database user")
	database := fl.String("database", "", "database name")
	path := fl.String("path", "", "SQLite path on the host")
	fl.Parse(args)
	if *key == "" {
		*key = os.Getenv("DBX_TUNNEL_KEY")
	}
	generated := *key == "" && !*external
	if generated {
		if err := tunnel.CheckPrivate(os.Stderr); err != nil {
			die(err)
		}
		*key = db.NewTunnelKey()
	}
	php, err := tunnel.Build(tunnel.Options{Key: *key, Writable: !*ro, SiteConfig: *site, ClientTarget: *client, ExternalKey: *external, ExpireDays: *days, NoExpiry: *never, AllowIPs: strings.Split(*ips, ","), Target: tunnel.Target{Driver: *driver, Host: *host, Port: *port, User: *user, Database: *database, Path: *path}})
	if err != nil {
		die(err)
	}
	if *out == "" {
		if !*external {
			if err := tunnel.CheckPrivate(os.Stdout); err != nil {
				die(err)
			}
		}
		if _, err := fmt.Print(php); err != nil {
			die(err)
		}

	} else if err := tunnel.Save(filepath.Clean(*out), php, *external); err != nil {
		die(err)
	}
	if generated {
		fmt.Fprintln(os.Stderr, "กุญแจ:", *key)
	}
}
