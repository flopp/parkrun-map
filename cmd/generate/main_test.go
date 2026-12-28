package main

import (
	"bytes"
	"encoding/xml"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flopp/parkrun-map/internal/parkrun"
)

func TestAlphabetEventGroupsAndArticleContent(t *testing.T) {
	events := []*parkrun.Event{
		{Id: "zulu", Name: "Zulu parkrun", Location: "Berlin"},
		{Id: "aachen", Name: "Aachen parkrun", Location: "Aachen"},
		{Id: "aepfel", Name: "Äpfel parkrun", Location: "Äpfelstadt"},
		{Id: "planned", Name: "Plan parkrun", Status: "geplant"},
		{Id: "closed", Name: "Closed parkrun", Status: "temporär geschlossen"},
	}
	groups := alphabetEventGroups(events)

	if got, want := len(groups), 26; got != want {
		t.Fatalf("alphabetEventGroups() returned %d groups, want %d", got, want)
	}
	if got, want := groups[0].Letter, "A"; got != want {
		t.Errorf("first group letter = %q, want %q", got, want)
	}
	if got, want := len(groups[0].Events), 2; got != want {
		t.Fatalf("A group contains %d events, want %d", got, want)
	}
	if got, want := groups[0].Events[0].Id, "aachen"; got != want {
		t.Errorf("first A event = %q, want %q", got, want)
	}
	if got, want := groups[25].Events[0].Id, "zulu"; got != want {
		t.Errorf("Z event = %q, want %q", got, want)
	}
	for _, group := range groups {
		for _, event := range group.Events {
			if event.Id == "planned" || event.Id == "closed" {
				t.Errorf("non-active event %q included in alphabet groups", event.Id)
			}
		}
	}

	content, err := os.ReadFile("../../data/articles/parkrun-alphabet/content.html")
	if err != nil {
		t.Fatalf("ReadFile() article content error = %v", err)
	}
	data := RenderData{AlphabetEvents: groups}
	tmpl, err := data.TemplateStr(string(content))
	if err != nil {
		t.Fatalf("TemplateStr() error = %v", err)
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		t.Fatalf("Execute() article content error = %v", err)
	}
	got := rendered.String()
	for _, want := range []string{
		`href="/aachen">Aachen parkrun</a>`,
		`href="/aepfel">Äpfel parkrun</a>`,
		"href=\"/zulu\">Zulu parkrun</a>",
		"X",
		"Aktuell ist kein aktiver parkrun mit diesem Anfangsbuchstaben gelistet.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered article content does not contain %q", want)
		}
	}
	for _, excluded := range []string{"Plan parkrun", "Closed parkrun"} {
		if strings.Contains(got, excluded) {
			t.Errorf("rendered article content unexpectedly includes %q", excluded)
		}
	}
}

func TestCitiesWithoutAndArticleContent(t *testing.T) {
	sheet := [][]string{
		{"NAME", "SIZE", "PARKRUN"},
		{"Berlin", "3700577", "1"},
		{"Duisburg", "500810", "0"},
		{"Wuppertal", "357243", "0"},
	}
	cities, err := parseCitiesWithout(sheet)
	if err != nil {
		t.Fatalf("parseCitiesWithout() error = %v", err)
	}
	if got, want := len(cities), 2; got != want {
		t.Fatalf("parseCitiesWithout() returned %d cities, want %d", got, want)
	}
	if got, want := cities[0].Name, "Duisburg"; got != want {
		t.Errorf("first city = %q, want %q", got, want)
	}
	if got, want := cities[0].Size, 500810; got != want {
		t.Errorf("first city size = %d, want %d", got, want)
	}

	content, err := os.ReadFile("../../data/articles/grosse-staedte-ohne-parkrun/content.html")
	if err != nil {
		t.Fatalf("ReadFile() article content error = %v", err)
	}
	data := RenderData{CitiesWithout: cities}
	tmpl, err := data.TemplateStr(string(content))
	if err != nil {
		t.Fatalf("TemplateStr() error = %v", err)
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		t.Fatalf("Execute() article content error = %v", err)
	}
	got := rendered.String()
	for _, want := range []string{
		`<strong>Duisburg</strong> (501000 Einwohner)`,
		`<strong>Wuppertal</strong> (357000 Einwohner)`,
		`Bevölkerungszahlen stammen von <a href="https://www.wikidata.org/">Wikidata</a> und sind auf die nächsten 1.000 gerundet`,
		`href="/articles/neuen-parkrun-starten.html"`,
		`href="/articles/course-design.html"`,
		`href="/articles/helferrollen.html"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered article content does not contain %q", want)
		}
	}
	if strings.Contains(got, "<strong>Berlin</strong>") {
		t.Error("rendered article content unexpectedly includes a city with a parkrun")
	}
}

type testSitemapURL struct {
	Loc string `xml:"loc"`
}

type testSitemapURLSet struct {
	XMLName xml.Name         `xml:"urlset"`
	Xmlns   string           `xml:"xmlns,attr"`
	URLs    []testSitemapURL `xml:"url"`
}

func TestWriteSitemap(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "sitemap.xml")

	data := RenderData{
		CanonicalUrls: []CanonicalUrl{
			{Url: "https://example.com/"},
			{Url: "https://example.com/articles/a?x=1&y=2"},
		},
	}

	if err := data.writeSitemap(filePath); err != nil {
		t.Fatalf("writeSitemap() error = %v", err)
	}

	content, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	if got, want := string(content[:len(xml.Header)]), xml.Header; got != want {
		t.Fatalf("xml header mismatch\nwant: %q\ngot:  %q", want, got)
	}

	var sitemap testSitemapURLSet
	if err := xml.Unmarshal(content, &sitemap); err != nil {
		t.Fatalf("Unmarshal() error = %v\ncontent:\n%s", err, string(content))
	}

	if sitemap.Xmlns != "http://www.sitemaps.org/schemas/sitemap/0.9" {
		t.Fatalf("xmlns mismatch: %q", sitemap.Xmlns)
	}

	if len(sitemap.URLs) != 2 {
		t.Fatalf("expected 2 URLs, got %d", len(sitemap.URLs))
	}

	if sitemap.URLs[0].Loc != "https://example.com/" {
		t.Fatalf("first URL mismatch: %q", sitemap.URLs[0].Loc)
	}

	if sitemap.URLs[1].Loc != "https://example.com/articles/a?x=1&y=2" {
		t.Fatalf("second URL mismatch: %q", sitemap.URLs[1].Loc)
	}
}

func TestWriteHtaccessRedirectsArticleIndex(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, ".htaccess")

	if err := (RenderData{}).writeHtaccess(filePath); err != nil {
		t.Fatalf("writeHtaccess() error = %v", err)
	}

	content, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	got := string(content)
	want := "RewriteCond %{THE_REQUEST} \\s/+articles/index\\.html(?:[\\s?]|$) [NC]\n" +
		"RewriteRule ^articles/index\\.html$ /articles/ [R=301,L]\n"
	if !strings.Contains(got, want) {
		t.Fatalf("article index redirect missing from .htaccess:\n%s", got)
	}
}

func TestBreadcrumbs(t *testing.T) {
	event := &parkrun.Event{Id: "aachen", Name: "Aachen parkrun"}
	article := &Article{Title: "Artikel Titel"}
	tests := []struct {
		name string
		data RenderData
		want []Breadcrumb
	}{
		{name: "home", data: RenderData{Nav: "map"}},
		{
			name: "list",
			data: RenderData{Nav: "list"},
			want: []Breadcrumb{{Name: "Startseite", Url: "/"}, {Name: "Alle Standorte"}},
		},
		{
			name: "event",
			data: RenderData{Nav: "list", Event: event},
			want: []Breadcrumb{{Name: "Startseite", Url: "/"}, {Name: "Alle Standorte", Url: "/liste.html"}, {Name: "Aachen parkrun"}},
		},
		{
			name: "articles",
			data: RenderData{Nav: "articles"},
			want: []Breadcrumb{{Name: "Startseite", Url: "/"}, {Name: "Artikel"}},
		},
		{
			name: "article",
			data: RenderData{Nav: "articles", Article: article},
			want: []Breadcrumb{{Name: "Startseite", Url: "/"}, {Name: "Artikel", Url: "/articles/"}, {Name: "Artikel Titel"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.data.Breadcrumbs()
			if len(got) != len(tt.want) {
				t.Fatalf("Breadcrumbs() returned %d items, want %d: %#v", len(got), len(tt.want), got)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("Breadcrumb %d = %#v, want %#v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestRender404Page(t *testing.T) {
	tempDir := t.TempDir()
	outputFile := filepath.Join(tempDir, "404.html")

	data := RenderData{}
	data.set("404 - Seite nicht gefunden", "Die angeforderte Seite wurde nicht gefunden.", "", "", "404")

	if err := data.render(outputFile,
		"../../data/templates/404.html",
		"../../data/templates/header.html",
		"../../data/templates/footer.html",
		"../../data/templates/tail.html",
	); err != nil {
		t.Fatalf("render() error = %v", err)
	}

	content, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	got := string(content)
	if strings.Contains(got, "rel=\"canonical\"") {
		t.Fatalf("404 page unexpectedly included a canonical URL: %s", got)
	}
	if !strings.Contains(got, `<meta name="robots" content="noindex">`) {
		t.Fatalf("404 page did not include noindex: %s", got)
	}
	for _, want := range []string{
		`<nav aria-label="breadcrumb">`,
		`<a href="/">Startseite</a>`,
		`<span aria-current="page">Seite nicht gefunden</span>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("404 page did not include breadcrumb %q: %s", want, got)
		}
	}
	if len(data.CanonicalUrls) != 0 {
		t.Fatalf("404 page unexpectedly added a sitemap URL: %#v", data.CanonicalUrls)
	}
}

func TestCopyResizedImages(t *testing.T) {
	sourceDir := t.TempDir()
	imagePath := filepath.Join(sourceDir, "location.jpg")
	sourceImage := image.NewRGBA(image.Rect(0, 0, 640, 320))
	for y := 0; y < 320; y++ {
		for x := 0; x < 640; x++ {
			sourceImage.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), A: 255})
		}
	}
	sourceFile, err := os.Create(imagePath)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := jpeg.Encode(sourceFile, sourceImage, nil); err != nil {
		t.Fatalf("jpeg.Encode() error = %v", err)
	}
	if err := sourceFile.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	destinationDir := filepath.Join(t.TempDir(), "images", "parkruns")
	if err := copyResizedImages(sourceDir, destinationDir); err != nil {
		t.Fatalf("copyResizedImages() error = %v", err)
	}

	outputPath := filepath.Join(destinationDir, "location.jpg")
	outputFile, err := os.Open(outputPath)
	if err != nil {
		t.Fatalf("Open() output image error = %v", err)
	}
	outputImage, err := jpeg.Decode(outputFile)
	if err != nil {
		t.Fatalf("jpeg.Decode() error = %v", err)
	}
	if err := outputFile.Close(); err != nil {
		t.Fatalf("Close() output image error = %v", err)
	}

	if got, want := outputImage.Bounds().Dx(), 256; got != want {
		t.Errorf("output width = %d, want %d", got, want)
	}
	if got, want := outputImage.Bounds().Dy(), 128; got != want {
		t.Errorf("output height = %d, want %d", got, want)
	}
}

func TestRenderPlannedPageImages(t *testing.T) {
	outputFile := filepath.Join(t.TempDir(), "planned.html")
	data := RenderData{
		Config: &Config{},
		PlannedDataTermin: []*PlannedData{
			{City: "Termin", Image: "images/parkruns/termin.jpg"},
		},
		PlannedDataTest: []*PlannedData{
			{City: "Test", Image: "images/parkruns/test.jpg"},
		},
		PlannedDataOther: []*PlannedData{
			{City: "Weitere", Image: "images/parkruns/weitere.jpg"},
			{City: "Ohne Bild"},
		},
	}
	data.set("Geplante parkruns", "Geplante parkruns", "https://example.com/planned.html", "", "planned")

	if err := data.render(outputFile,
		"../../data/templates/planned.html",
		"../../data/templates/header.html",
		"../../data/templates/footer.html",
		"../../data/templates/tail.html",
	); err != nil {
		t.Fatalf("render() error = %v", err)
	}

	content, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	got := string(content)
	for _, image := range []string{
		"/images/parkruns/termin.jpg",
		"/images/parkruns/test.jpg",
		"/images/parkruns/weitere.jpg",
	} {
		if !strings.Contains(got, image) {
			t.Errorf("rendered page does not include image %q", image)
		}
	}

	if got, want := strings.Count(got, `class="planned-card-image"`), 3; got != want {
		t.Errorf("rendered image count = %d, want %d", got, want)
	}
}

func TestSameCalendarDateAcrossTimeZones(t *testing.T) {
	cest := time.FixedZone("CEST", 2*60*60)
	cancellationDate := time.Date(2026, time.October, 24, 0, 0, 0, 0, time.UTC)
	latestDate := time.Date(2026, time.October, 24, 0, 0, 0, 0, cest)

	if cancellationDate.Equal(latestDate) {
		t.Fatal("test dates unexpectedly represent the same instant")
	}
	if !sameCalendarDate(cancellationDate, latestDate) {
		t.Errorf("sameCalendarDate(%v, %v) = false, want true", cancellationDate, latestDate)
	}
	if sameCalendarDate(cancellationDate, latestDate.AddDate(0, 0, 1)) {
		t.Errorf("sameCalendarDate(%v, %v) = true, want false", cancellationDate, latestDate.AddDate(0, 0, 1))
	}
}
