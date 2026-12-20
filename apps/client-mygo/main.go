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
	officialURL := flag.String("official-url", "", "Override Tinadec Official Hub URL (default https://denv.lincube.top)")
	flag.Parse()

	model := app.NewAppModel(app.Options{
		OfficialURL: *officialURL,
		MobileMode:  *mobilePreview,
		PostToUI:    mygo.RunOnMain,
	})
	defer model.Close()

	width, height := 1280, 820
	if *mobilePreview {
		width, height = 420, 820
	}

	mygo.App.WhenReady(func() {
		var win *mygo.Window
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:             "TinadecDenv",
			Width:             width,
			Height:            height,
			MinWidth:          360,
			MinHeight:         560,
			TitleBarStyle:     mygo.TitleBarHidden,
			HideWindowButtons: true,
			Content:           ui.View(model.Render),
		})
		model.SetFilePicker(func(title string, imagesOnly bool) ([]string, error) {
			opts := mygo.OpenDialogOptions{
				Parent:   win,
				Title:    title,
				Multiple: !imagesOnly,
			}
			if imagesOnly {
				opts.Filters = []mygo.FileFilter{
					{Name: "Images", Extensions: []string{"png", "jpg", "jpeg", "webp", "gif"}, MIMETypes: []string{"image/*"}},
				}
			}
			return mygo.Dialog.Open(opts)
		})
		model.SetWindowControls(&app.WindowControls{
			Minimize: func() { win.Minimize() },
			ToggleMax: func() {
				if win.IsMaximized() {
					win.Unmaximize()
				} else {
					win.Maximize()
				}
			},
			IsMaximized: func() bool { return win.IsMaximized() },
			Close:       func() { win.Close() },
			Focus:       func() { win.Focus() },
		})
		win.Show()
		model.Bootstrap()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
