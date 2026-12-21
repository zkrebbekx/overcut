package web

import (
	"io/fs"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestFS(t *testing.T) {
	Convey("Given the embedded web app", t, func() {
		Convey("When it is opened", func() {
			ui, err := FS()
			Convey("Then index.html is at the root", func() {
				So(err, ShouldBeNil)
				_, err := fs.Stat(ui, "index.html")
				So(err, ShouldBeNil)
			})
		})
	})
}
