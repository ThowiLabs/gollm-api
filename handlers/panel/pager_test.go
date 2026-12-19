package panel

import (
	"fmt"
	"strings"
	"testing"
)

func TestPageWindowAcotada(t *testing.T) {
	cases := []struct {
		current, pages int
		want           string
	}{
		{1, 1, "[1]"},
		{1, 10, "[1 2 3 4]"},
		{5, 10, "[4 5 6 7]"},
		{10, 10, "[7 8 9 10]"},
		{3, 3, "[1 2 3]"},
		{99, 10, "[7 8 9 10]"},
	}
	for _, c := range cases {
		if got := fmt.Sprint(pageWindow(c.current, c.pages)); got != c.want {
			t.Errorf("pageWindow(%d,%d) = %s, quiero %s", c.current, c.pages, got, c.want)
		}
	}
}

func TestRenderPagerCuatroNumeros(t *testing.T) {
	html := renderPager(5, 25, 250, func(p int) string { return fmt.Sprintf("/x?page=%d", p) })
	for _, want := range []string{"Anterior", "Siguiente", ">4<", ">5<", ">6<", ">7<", `aria-current="page"`} {
		if !strings.Contains(html, want) {
			t.Errorf("pager sin %q: %s", want, html)
		}
	}
	for _, banned := range []string{">1<", ">10<"} {
		if strings.Contains(html, banned) {
			t.Errorf("pager con número fuera de ventana %q: %s", banned, html)
		}
	}
	if got := renderPager(1, 25, 10, func(p int) string { return "/x" }); got != "" {
		t.Errorf("una sola página no pinta pager: %q", got)
	}
}
