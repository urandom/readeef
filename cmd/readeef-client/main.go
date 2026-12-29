package main

import (
	"fmt"
	"log"
	"net/url"

	webview "github.com/webview/webview_go"
)

func main() {
	cfg, err := readConfig()
	if err != nil {
		log.Println("Error reading config file:", err)
	}

	w := webview.New(true)
	defer w.Destroy()
	w.SetTitle("readeef")
	if err := w.Bind("openLink", func(link string) error {
		if err := validateURL(link); err != nil {
			return err
		}
		return open(link)
	}); err != nil {
		log.Fatal(err)
	}
	w.Init(`
document.addEventListener('open-link', event => {
	event.preventDefault();
	window.openLink(event.detail).catch(alert);
});
`)
	if cfg.URL == "" {
		w.SetSize(640, 480, webview.HintNone)
		if err := w.Bind("setServer", func(link string) error {
			if err := validateURL(link); err != nil {
				return err
			}
			if err := writeConfig(config{URL: link}); err != nil {
				return err
			}
			w.Dispatch(func() {
				w.Unbind("setServer")
				w.SetSize(1280, 720, webview.HintNone)
				w.Navigate(link)
			})
			return nil
		}); err != nil {
			log.Fatal(err)
		}
		w.SetHtml(settingsHTML)
	} else {
		w.SetSize(1280, 720, webview.HintNone)
		w.Navigate(cfg.URL)
	}
	w.Run()
}

func validateURL(link string) error {
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("expected an absolute HTTP or HTTPS URL")
	}
	return nil
}

const settingsHTML = `
<!doctype html>
<html>
	<body>
		<form>
			<h1>Please enter the URL of your readeef server:</h1>
			<input type="url" name="server" placeholder="readeef URL" required>
			<input type="submit">
		</form>
		<script>
		document.querySelector('form').onsubmit = event => {
			event.preventDefault();
			window.setServer(event.target.elements.server.value).catch(alert);
		};
		</script>
	</body>
</html>
`
