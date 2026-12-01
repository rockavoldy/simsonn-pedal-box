package main

import (
	"flag"
	"log"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

var version = "0.1.9"

func main() {
	sim := flag.Bool("sim", false, "start in simulator mode")
	debug := new(bool)
	if debugEnabled {
		debug = flag.Bool("debug", false, "write a debug log and USB trace to the per-user PedalBox logs folder")
	}
	flag.Parse()

	var dbg *debugSession
	if *debug {
		var err error
		dbg, err = startDebugLog()
		if err != nil {
			log.Printf("debug logging disabled: %v", err)
		} else {
			defer dbg.Close()
			log.Printf("debug files: %s", dbg.DebugLogDir())
		}
	}

	traceFile := ""
	if dbg != nil {
		traceFile = dbg.tracePath
	}
	log.Printf("starting SIMSONN Pedal Box %s (os=%s)", version, runtime.GOOS)
	svc := NewPedalService(version, *sim && simulatorEnabled, simulatorEnabled, debugEnabled, traceFile)
	app := application.New(application.Options{
		Name:        "SIMSONN Pedal Box",
		Description: "Calibration, deadzone and response-curve editor for the SIMSONN Plus X",
		Services: []application.Service{
			application.NewService(svc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	app.HandleStream("live", svc.LiveStream)

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "SIMSONN Pedal Box",
		Width:            1180,
		Height:           780,
		MinWidth:         960,
		MinHeight:        640,
		BackgroundColour: application.NewRGB(11, 14, 20),
		URL:              "/",
	})

	if err := app.Run(); err != nil {
		log.Printf("application exited with error: %v", err)
		log.Fatal(err)
	}
	log.Printf("application exited normally")
}
