package main

import (
	"flag"
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/client-mygo/internal/app"
)

func main() {
	mobilePreview := flag.Bool("mobile", false, "Launch in Mobile Bottom-Tab preview layout (420x820)")
	serverURL := flag.String("server", "", "Override TinadecDenv backend server URL")
	flag.Parse()

	model := app.NewAppModel(app.Options{
		ServerURL:  *serverURL,
		MobileMode: *mobilePreview,
		PostToUI:   mygo.RunOnMain,
	})
	defer model.Close()

	width, height := 1280, 820
	if *mobilePreview {
		width, height = 420, 820
	}

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "TinadecDenv",
			Width:     width,
			Height:    height,
			MinWidth:  360,
			MinHeight: 560,
			Content:   ui.View(model.Render),
		})
		win.Show()
		model.Bootstrap()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
