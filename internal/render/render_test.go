package render_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/render"
	"github.com/nexusknox/studymate/internal/testutil"
	"github.com/nexusknox/studymate/internal/validation"
	"github.com/nexusknox/studymate/web"
)

func newRenderer(t *testing.T) *render.Renderer {
	t.Helper()
	r, err := render.New(web.Templates(), testutil.DiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var user = &models.User{ID: 1, DisplayName: "Amina Student", Email: "amina@example.com"}

func pages() map[string]*render.PageData {
	return map[string]*render.PageData{
		"home":      {CSRFToken: "tok"},
		"login":     {CSRFToken: "tok", Form: map[string]string{"email": "a@b.co"}},
		"register":  {CSRFToken: "tok", Errors: validation.Errors{"email": "bad"}},
		"dashboard": {CSRFToken: "tok", CurrentUser: user, Nav: "dashboard"},
		"settings":  {CSRFToken: "tok", CurrentUser: user, Nav: "settings", Flash: "Saved"},
		"error":     {CSRFToken: "tok", Data: map[string]any{"Status": 404, "Heading": "Not found", "Message": "x"}},
	}
}

func TestAllPagesRender(t *testing.T) {
	r := newRenderer(t)
	for page, data := range pages() {
		t.Run(page, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.Render(rec, http.StatusOK, page, data)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), "</html>") {
				t.Error("layout not rendered")
			}
		})
	}
}

// Every POST form must carry the CSRF token, otherwise the CSRF middleware
// would reject it.
func TestEveryPostFormHasCSRFToken(t *testing.T) {
	r := newRenderer(t)
	formRe := regexp.MustCompile(`(?s)<form[^>]*method="post"[^>]*>(.*?)</form>`)
	for page, data := range pages() {
		rec := httptest.NewRecorder()
		r.Render(rec, http.StatusOK, page, data)
		for _, m := range formRe.FindAllStringSubmatch(rec.Body.String(), -1) {
			if !strings.Contains(m[1], `name="csrf_token" value="tok"`) {
				t.Errorf("page %s has a POST form without a CSRF token", page)
			}
		}
	}
}

func TestRenderEscapesUserInput(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	evil := &models.User{DisplayName: `<script>alert(1)</script>`, Email: "x@y.z"}
	r.Render(rec, http.StatusOK, "dashboard", &render.PageData{CurrentUser: evil})
	if strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
		t.Error("user input was not escaped")
	}
}

func TestRenderUnknownPage(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	r.Render(rec, http.StatusOK, "nope", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d", rec.Code)
	}
}
