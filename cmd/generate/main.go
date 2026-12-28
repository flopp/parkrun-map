package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/flopp/go-googlesheetswrapper"
	"github.com/flopp/parkrun-map/internal/osm"
	"github.com/flopp/parkrun-map/internal/parkrun"
	"github.com/flopp/parkrun-map/internal/utils"
	"golang.org/x/image/draw"
	"golang.org/x/net/html"
)

type CanonicalUrl struct {
	Url     string
	Updated string
}

type Breadcrumb struct {
	Name string
	Url  string
}

type RenderData struct {
	Config            *Config
	Event             *parkrun.Event
	Events            []*parkrun.Event
	AlphabetEvents    []AlphabetEventGroup
	CitiesWithout     []CityWithout
	PlannedDataTermin []*PlannedData
	PlannedDataTest   []*PlannedData
	PlannedDataOther  []*PlannedData
	Article           *Article
	Articles          []*Article
	ActiveEvents      int
	PlannedEvents     int
	ArchivedEvents    int
	UmamiJsFile       string
	JsFiles           []string
	CssFiles          []string
	Title             string
	Description       string
	Canonical         string
	SocialImage       string
	StructuredData    template.HTML
	Nav               string
	Timestamp         string
	Updated           string
	CanonicalUrls     []CanonicalUrl
	NoRewrite         bool
}

type AlphabetEventGroup struct {
	Letter string
	Events []*parkrun.Event
}

type CityWithout struct {
	Name string
	Size int
}

func (c CityWithout) RoundedSize() int {
	return (c.Size + 500) / 1000 * 1000
}

func alphabetEventGroups(events []*parkrun.Event) []AlphabetEventGroup {
	groups := make([]AlphabetEventGroup, 26)
	groupIndexes := make(map[rune]int, 26)
	for i, letter := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		groups[i].Letter = string(letter)
		groupIndexes[letter] = i
	}

	for _, event := range events {
		if !event.Active() {
			continue
		}

		name := strings.TrimSpace(event.FixedName())
		if name == "" {
			continue
		}
		var letter rune
		for _, firstRune := range name {
			letter = unicode.ToUpper(firstRune)
			break
		}
		switch letter {
		case 'Ä':
			letter = 'A'
		case 'Ö':
			letter = 'O'
		case 'Ü':
			letter = 'U'
		}
		if index, ok := groupIndexes[letter]; ok {
			groups[index].Events = append(groups[index].Events, event)
		}
	}

	for i := range groups {
		sort.Slice(groups[i].Events, func(a, b int) bool {
			return strings.ToLower(groups[i].Events[a].FixedName()) < strings.ToLower(groups[i].Events[b].FixedName())
		})
	}
	return groups
}

func (data *RenderData) set(title, description, canonical, updated string, nav string) {
	data.Title = title
	data.Description = description
	data.Canonical = canonical
	data.Updated = updated
	data.Nav = nav
}

func (data RenderData) Breadcrumbs() []Breadcrumb {
	if data.Nav == "map" {
		return nil
	}

	items := []Breadcrumb{{Name: "Startseite", Url: "/"}}
	switch data.Nav {
	case "list":
		if data.Event != nil {
			return append(items,
				Breadcrumb{Name: "Alle Standorte", Url: "/liste.html"},
				Breadcrumb{Name: data.Event.FixedName()},
			)
		}
		items = append(items, Breadcrumb{Name: "Alle Standorte"})
	case "articles":
		if data.Article != nil {
			return append(items,
				Breadcrumb{Name: "Artikel", Url: "/articles/"},
				Breadcrumb{Name: data.Article.Title},
			)
		}
		items = append(items, Breadcrumb{Name: "Artikel"})
	case "planned":
		items = append(items, Breadcrumb{Name: "Geplante parkruns"})
	case "info":
		items = append(items, Breadcrumb{Name: "Info"})
	case "datenschutz":
		items = append(items, Breadcrumb{Name: "Datenschutz"})
	case "impressum":
		items = append(items, Breadcrumb{Name: "Impressum"})
	case "404":
		items = append(items, Breadcrumb{Name: "Seite nicht gefunden"})
	default:
		return nil
	}
	return items
}

func (data *RenderData) setStructuredData(schemas ...map[string]interface{}) {
	payload := map[string]interface{}{
		"@context": "https://schema.org",
		"@graph":   schemas,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Errorf("cannot encode structured data: %w", err))
	}
	data.StructuredData = template.HTML(`<script type="application/ld+json">` + string(encoded) + `</script>`)
}

func breadcrumbSchema(items ...map[string]string) map[string]interface{} {
	listItems := make([]map[string]interface{}, 0, len(items))
	for position, item := range items {
		listItem := map[string]interface{}{
			"@type":    "ListItem",
			"position": position + 1,
			"name":     item["name"],
		}
		if item["url"] != "" {
			listItem["item"] = item["url"]
		}
		listItems = append(listItems, listItem)
	}
	return map[string]interface{}{
		"@type":           "BreadcrumbList",
		"itemListElement": listItems,
	}
}

func (data *RenderData) eventPath(eventID string) string {
	if data.NoRewrite {
		return fmt.Sprintf("/%s.html", eventID)
	}

	return "/" + eventID
}

func (data *RenderData) TemplateStr(templateContent string) (t *template.Template, err error) {
	return template.New("t").Funcs(template.FuncMap{
		"EventPath": data.eventPath,
	}).Parse(templateContent)
}

func (data *RenderData) Template(templateFiles ...string) (t *template.Template, err error) {
	return template.New("t").Funcs(template.FuncMap{
		"EventPath": data.eventPath,
	}).ParseFiles(templateFiles...)
}

func (data *RenderData) render(outputFile string, templateFiles ...string) error {
	fmt.Printf("Rendering %s with templates: %v\n", outputFile, templateFiles)

	tmpl, err := data.Template(templateFiles...)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(outputFile), 0770); err != nil {
		return err
	}

	f, err := os.Create(outputFile)
	if err != nil {
		return err
	}
	defer f.Close()

	if err = tmpl.ExecuteTemplate(f, filepath.Base(templateFiles[0]), data); err != nil {
		return err
	}

	// only collect "real" pages for sitemap
	if data.Canonical != "" && !strings.HasSuffix(data.Canonical, "404.html") {
		data.CanonicalUrls = append(data.CanonicalUrls, CanonicalUrl{Url: data.Canonical, Updated: data.Updated})
	}

	return nil
}

func (data RenderData) writeSitemap(filePath string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	type sitemapURL struct {
		Loc     string `xml:"loc"`
		LastMod string `xml:"lastmod,omitempty"`
	}

	type sitemapURLSet struct {
		XMLName xml.Name     `xml:"urlset"`
		Xmlns   string       `xml:"xmlns,attr"`
		URLs    []sitemapURL `xml:"url"`
	}

	urls := make([]sitemapURL, 0, len(data.CanonicalUrls))
	for _, canurl := range data.CanonicalUrls {
		urls = append(urls, sitemapURL{Loc: canurl.Url, LastMod: canurl.Updated})
	}

	if _, err = f.WriteString(xml.Header); err != nil {
		return err
	}

	encoder := xml.NewEncoder(f)
	encoder.Indent("", "  ")
	if err := encoder.Encode(sitemapURLSet{
		Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  urls,
	}); err != nil {
		return err
	}

	if err := encoder.Flush(); err != nil {
		return err
	}

	return nil
}

func (data RenderData) writeHtaccess(filePath string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err = f.WriteString("RewriteEngine On\n"); err != nil {
		return err
	}

	if _, err = f.WriteString("ErrorDocument 404 /404.html\n"); err != nil {
		return err
	}

	// redirect all www requests to non-www
	if _, err = f.WriteString("\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteCond %{HTTP_HOST} ^www\\.(.*)$ [NC]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteRule ^(.*)$ https://%1/$1 [R=301,L]\n"); err != nil {
		return err
	}

	// for all parkrun ids:
	// map extensionless URLs to .html file (e.g. for "/${ID}", serve the "/${ID}.html" file
	// redirect .html URLs to extensionless URLs (e.g. redirect "/${ID}.html" to "/${ID}")
	if _, err = f.WriteString("\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteBase /\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteCond %{THE_REQUEST} \\s/+index\\.html(?:[\\s?]|$) [NC]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteRule ^index\\.html$ / [R=301,L]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteCond %{THE_REQUEST} \\s/+articles/index\\.html(?:[\\s?]|$) [NC]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteRule ^articles/index\\.html$ /articles/ [R=301,L]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteRule ^articles/geplante-parkruns\\.html$ /planned.html [R=301,L]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteRule ^wittelsbacherpark$ /wittelsbacher [R=301,L]\n"); err != nil {
		return err
	}
	if _, err = f.WriteString("RewriteRule ^wittelsbacherpark.html$ /wittelsbacher [R=301,L]\n"); err != nil {
		return err
	}
	for _, event := range data.Events {
		if _, err = f.WriteString(fmt.Sprintf("RewriteRule ^%s/?$ %s.html [L]\n", event.Id, event.Id)); err != nil {
			return err
		}
		if _, err = f.WriteString(fmt.Sprintf("RewriteCond %%{THE_REQUEST} \\s/+%s\\.html(?:[\\s?]|$) [NC]\n", event.Id)); err != nil {
			return err
		}
		if _, err = f.WriteString(fmt.Sprintf("RewriteRule ^%s.html$ %s [R=301,L]\n", event.Id, event.Id)); err != nil {
			return err
		}
	}

	return nil
}

func (data RenderData) writeMarkdownList(filePath string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	// create a markdown list with all parkruns (+ links to the detail pages)
	for _, event := range data.Events {
		// create a markdown list item for the event
		status := ""
		if event.Archived() {
			status = " - archived"
		} else if event.TemporarilyClosed() {
			status = " - temporarily closed"
		} else if event.Planned() {
			status = " - planned"
		}
		if _, err = f.WriteString(fmt.Sprintf("- [%s / %s](https://parkruns.de/%s)%s\n", event.Name, event.FixedLocation(), event.Id, status)); err != nil {
			return err
		}
	}

	return nil
}

func (data RenderData) writeRobotsTxt(filePath string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := f.WriteString("User-agent: *\n"); err != nil {
		return err
	}

	if _, err := f.WriteString("Allow: /\n"); err != nil {
		return err
	}

	if _, err := f.WriteString("Sitemap: https://" + data.Config.Domain + "/sitemap.xml\n"); err != nil {
		return err
	}

	return nil
}

func (data RenderData) writeLLMSTxt(filePath string) error {
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	info := "Website: " + data.Config.Domain + "\n" +
		"\n" +
		"Description: Overview and map of all parkrun locations in Germany. The site provides information for each parkrun event, including course map, statistics, links, and further details.\n" +
		"\n" +
		"Site structure:\n" +
		"- / (index.html): Map overview of all parkruns\n" +
		"- /liste.html: List of all parkruns with details\n" +
		"- /info.html: General information\n" +
		"- /articles/: Informative articles about parkrun-related topics\n" +
		"- /datenschutz.html: Privacy policy\n" +
		"- /impressum.html: Legal notice\n" +
		"- /[event-id].html: Detail page for each parkrun location\n"

	for _, article := range data.Articles {
		info += "- /articles/" + article.Slug + ".html: " + article.Title + "\n"
	}

	// List all event subpages
	for _, event := range data.Events {
		info += "  - /" + event.Id + ".html: " + event.Name + " (" + event.Location + ")\n"
	}

	info += "\n" +
		"Technologies:\n" +
		"- Leaflet (maps)\n" +
		"- DataTables (tables)\n" +
		"- Blades CSS (design)\n" +
		"\n" +
		"Contact: see Legal notice (/impressum.html)\n" +
		"Last updated: " + data.Timestamp + "\n"

	if _, err := f.WriteString(info); err != nil {
		return err
	}
	return nil
}

type PathBuilder string

func (p PathBuilder) Path(items ...string) string {
	joined := string(p)
	for _, item := range items {
		joined = fmt.Sprintf("%s/%s", joined, item)
	}
	return joined
}

func randomDuration(min, max time.Duration) time.Duration {
	delta := max - min
	return min + time.Duration(rand.Int63n(int64(delta+1)))
}

func mustCreateIndexNow(indexnow string, outputDir string) {
	indexNowFile := filepath.Join(outputDir, fmt.Sprintf("%s.txt", indexnow))
	if err := os.WriteFile(indexNowFile, []byte(indexnow), 0644); err != nil {
		panic(fmt.Errorf("while writing indexnow file %s: %w", indexNowFile, err))
	}
}

type GoogleConfig struct {
	ApiKey   string `json:"ApiKey"`
	SheetsId string `json:"SheetsId"`
}

type Article struct {
	Slug      string        `json:"slug"`
	Title     string        `json:"title"`
	Summary   string        `json:"summary"`
	Published string        `json:"published"`
	Updated   string        `json:"updated"`
	Content   template.HTML `json:"content"`
	UpdatedAt time.Time
}

type rawArticle struct {
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Summary   string `json:"summary"`
	Published string `json:"published"`
	Updated   string `json:"updated"`
}

func loadArticles(articlesDir string) ([]*Article, error) {
	entries, err := os.ReadDir(articlesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []*Article{}, nil
		}
		return nil, err
	}

	articles := make([]*Article, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		articleFile := filepath.Join(articlesDir, entry.Name(), "meta.json")
		articleJSON, err := os.ReadFile(articleFile)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("while reading article file %s: %w", articleFile, err)
		}

		raw := rawArticle{}
		if err := json.Unmarshal(articleJSON, &raw); err != nil {
			return nil, fmt.Errorf("while parsing article file %s: %w", articleFile, err)
		}

		slug := strings.TrimSpace(raw.Slug)
		if slug == "" {
			slug = entry.Name()
		}
		if strings.Contains(slug, "/") || strings.Contains(slug, "\\") {
			return nil, fmt.Errorf("invalid article slug in %s: %s", articleFile, slug)
		}

		contentPath := filepath.Join(articlesDir, entry.Name(), "content.html")
		contentBytes, err := os.ReadFile(contentPath)
		if err != nil {
			return nil, fmt.Errorf("while reading article content file %s: %w", contentPath, err)
		}

		updatedAt := time.Time{}
		if raw.Published != "" {
			t, err := time.Parse("2006-01-02", raw.Published)
			if err != nil {
				return nil, fmt.Errorf("while parsing published date in %s: %w", articleFile, err)
			}
			updatedAt = t
		}
		if raw.Updated != "" {
			t, err := time.Parse("2006-01-02", raw.Updated)
			if err != nil {
				return nil, fmt.Errorf("while parsing updated date in %s: %w", articleFile, err)
			}
			updatedAt = t
		}

		article := &Article{
			Slug:      slug,
			Title:     strings.TrimSpace(raw.Title),
			Summary:   strings.TrimSpace(raw.Summary),
			Published: strings.TrimSpace(raw.Published),
			Updated:   strings.TrimSpace(raw.Updated),
			Content:   template.HTML(contentBytes),
			UpdatedAt: updatedAt,
		}
		if article.Title == "" {
			return nil, fmt.Errorf("missing title in %s", articleFile)
		}
		if article.Summary == "" {
			article.Summary = article.Title
		}
		articles = append(articles, article)
	}

	sort.Slice(articles, func(i, j int) bool {
		if articles[i].Published == articles[j].Published {
			return articles[i].Title < articles[j].Title
		}
		return articles[i].Published > articles[j].Published
	})

	return articles, nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0770); err != nil {
		return err
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}

	return nil
}

func copyArticleAssets(srcDir, dstDir string) error {
	if !utils.FileExists(srcDir) {
		return nil
	}

	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if filepath.Base(path) == "meta.json" {
			return nil
		}

		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		dstFile := filepath.Join(dstDir, rel)
		return copyFile(path, dstFile)
	})
}

func copyResizedImages(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		extension := strings.ToLower(filepath.Ext(path))
		if extension != ".jpg" && extension != ".jpeg" {
			return nil
		}

		input, err := os.Open(path)
		if err != nil {
			return err
		}
		original, decodeErr := jpeg.Decode(input)
		closeErr := input.Close()
		if decodeErr != nil {
			return fmt.Errorf("decoding %s: %w", path, decodeErr)
		}
		if closeErr != nil {
			return closeErr
		}

		bounds := original.Bounds()
		width, height := bounds.Dx(), bounds.Dy()
		resizedWidth, resizedHeight := width, height
		if width > 256 || height > 256 {
			if width >= height {
				resizedWidth = 256
				resizedHeight = max(1, (height*256+width/2)/width)
			} else {
				resizedHeight = 256
				resizedWidth = max(1, (width*256+height/2)/height)
			}
		}

		resized := image.Image(original)
		if resizedWidth != width || resizedHeight != height {
			destination := image.NewRGBA(image.Rect(0, 0, resizedWidth, resizedHeight))
			draw.CatmullRom.Scale(destination, destination.Bounds(), original, bounds, draw.Over, nil)
			resized = destination
		}

		relativePath, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(dstDir, relativePath)
		if err := os.MkdirAll(filepath.Dir(destination), 0770); err != nil {
			return err
		}
		output, err := os.Create(destination)
		if err != nil {
			return err
		}
		encodeErr := jpeg.Encode(output, resized, &jpeg.Options{Quality: 85})
		closeErr = output.Close()
		if encodeErr != nil {
			return fmt.Errorf("encoding %s: %w", destination, encodeErr)
		}
		if closeErr != nil {
			return closeErr
		}
		return nil
	})
}

type Config struct {
	Domain         string       `json:"domain"`
	IndexNow       string       `json:"indexnow"`
	Google         GoogleConfig `json:"google"`
	UmamiWebsiteID string       `json:"UmamiWebsiteID"`
}

func unmarshalConfig(content []byte, config *Config) error {
	if err := json.Unmarshal(content, config); err != nil {
		return fmt.Errorf("while unmarshalling config: %w", err)
	}
	return nil
}

func val(cols map[string]int, row []string, name string) string {
	idx, found := cols[name]
	if !found {
		panic(fmt.Sprintf("column %s not found", name))
	}
	if idx >= len(row) {
		return ""
	}
	return row[idx]
}

type PlannedData struct {
	Name        string
	City        string
	State       string
	Description template.HTML
	Status      string
	Added       string
	Start       string
	Links       []parkrun.Link
	Image       string
}

func (p *PlannedData) NormalizedCity() string {
	return strings.ToLower(strings.ReplaceAll(p.City, " ", "-"))
}

func plannedDataFromEvent(event *parkrun.Event) *PlannedData {
	links := make([]parkrun.Link, 0)
	links = append(links, parkrun.Link{Name: fmt.Sprintf("%s bei parkruns.de", event.Name), Url: event.Id})
	links = append(links, event.Links()...)
	return &PlannedData{
		Name:        event.FixedName(),
		City:        event.FixedLocation(),
		State:       event.State(),
		Description: event.Description,
		Status:      event.Status,
		Added:       "",
		Start:       event.First(),
		Links:       links,
		Image:       "",
	}
}

func parseCitiesWithout(sheet [][]string) ([]CityWithout, error) {
	columns, err := googlesheetswrapper.ExtractHeader(sheet, []string{"NAME", "SIZE", "PARKRUN"}, false)
	if err != nil {
		return nil, fmt.Errorf("extracting header from citieswithout sheet: %w", err)
	}

	cities := make([]CityWithout, 0)
	for i, row := range sheet[1:] {
		name := strings.TrimSpace(val(columns, row, "NAME"))
		hasParkrun, err := strconv.ParseBool(strings.TrimSpace(val(columns, row, "PARKRUN")))
		if err != nil {
			return nil, fmt.Errorf("parsing PARKRUN in citieswithout row %d: %w", i+2, err)
		}
		if hasParkrun {
			continue
		}

		size, err := strconv.Atoi(strings.TrimSpace(val(columns, row, "SIZE")))
		if err != nil {
			return nil, fmt.Errorf("parsing SIZE in citieswithout row %d: %w", i+2, err)
		}
		if name == "" {
			return nil, fmt.Errorf("missing NAME in citieswithout row %d", i+2)
		}
		cities = append(cities, CityWithout{Name: name, Size: size})
	}
	return cities, nil
}

func loadGoogleSheetsData(apiKey, sheetsId string) (map[string]*parkrun.ParkrunInfo, []PlannedData, []CityWithout, error) {
	ctx := context.Background()
	client, err := googlesheetswrapper.New(apiKey, sheetsId)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("creating sheets client: %w", err)
	}
	allSheets, err := client.ReadAll(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("reading all sheets: %w", err)
	}

	sheet, found := allSheets["data"]
	if !found {
		return nil, nil, nil, fmt.Errorf("sheet 'data' not found")
	}

	// parse & validate columns
	columns, err := googlesheetswrapper.ExtractHeader(sheet, []string{
		"id", "updated", "name", "city", "state", "location", "description", "status", "first", "coordinates",
		"route_type", "google_route_id", "google_maps_url",
		"instagram", "facebook", "strava-club", "strava-segment",
		"link1", "link2", "link3", "link4", "link5"},
		false)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("extracting header: %w", err)
	}

	parkrunInfos := make(map[string]*parkrun.ParkrunInfo)
	for i, row := range sheet[1:] {
		id := val(columns, row, "id")
		updatedStr := val(columns, row, "updated")
		updated, err := time.Parse("2006-01-02", updatedStr)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("parsing updated date in row %d: %w", i+2, err)
		}
		name := val(columns, row, "name")
		city := val(columns, row, "city")
		state := val(columns, row, "state")
		location := val(columns, row, "location")
		description := val(columns, row, "description")
		routeType := val(columns, row, "route_type")
		routeId := val(columns, row, "google_route_id")
		googleMaps := val(columns, row, "google_maps_url")
		first := val(columns, row, "first")
		if first == "?" {
			first = "-"
		}
		status := val(columns, row, "status")
		coordinates := val(columns, row, "coordinates")
		instagram := val(columns, row, "instagram")
		facebook := val(columns, row, "facebook")
		stravaClub := val(columns, row, "strava-club")
		stravaSegment := val(columns, row, "strava-segment")

		links := make([]parkrun.Link, 0)
		if instagram != "" {
			links = append(links, parkrun.Link{
				Name: "Instagram",
				Url:  instagram,
			})
		}
		if facebook != "" {
			links = append(links, parkrun.Link{
				Name: "Facebook",
				Url:  facebook,
			})
		}
		if stravaClub != "" {
			links = append(links, parkrun.Link{
				Name: "Strava Club",
				Url:  stravaClub,
			})
		}
		if stravaSegment != "" {
			links = append(links, parkrun.Link{
				Name: "Strava Segment",
				Url:  stravaSegment,
			})
		}
		for j := 1; j <= 5; j++ {
			linkStr := val(columns, row, fmt.Sprintf("link%d", j))
			//log.Printf("row %d link%d: %s", i+2, j, linkStr)
			if linkStr != "" {
				link, err := parkrun.ParseLink(linkStr)
				if err != nil {
					return nil, nil, nil, fmt.Errorf("parsing link in row %d: %w", i+2, err)
				}
				links = append(links, link)
			}
		}
		//log.Printf("links: %d\n", len(links))

		parkrunInfos[id] = &parkrun.ParkrunInfo{
			Id:          id,
			Name:        name,
			City:        city,
			State:       state,
			Location:    location,
			Description: description,
			RouteType:   routeType,
			RouteID:     routeId,
			GoogleMaps:  googleMaps,
			Updated:     updated,
			First:       first,
			Status:      status,
			Coordinates: coordinates,
			Links:       links,
		}
	}

	plannedData := make([]PlannedData, 0)

	plannedSheet, found := allSheets["planned"]
	if !found {
		return nil, nil, nil, fmt.Errorf("sheet 'planned' not found")
	}
	plannedColumns, err := googlesheetswrapper.ExtractHeader(plannedSheet, []string{"name", "city", "state", "description", "status", "added", "start", "link1", "link2", "link3"}, false)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("extracting header from planned sheet: %w", err)
	}

	for _, row := range plannedSheet[1:] {
		name := val(plannedColumns, row, "name")
		city := val(plannedColumns, row, "city")
		state := val(plannedColumns, row, "state")
		description := val(plannedColumns, row, "description")
		status := val(plannedColumns, row, "status")
		added := val(plannedColumns, row, "added")
		start := val(plannedColumns, row, "start")
		links := []parkrun.Link{}
		for _, key := range []string{"link1", "link2", "link3"} {
			link, err := parkrun.ParseLink(val(plannedColumns, row, key))
			if err != nil {
				return nil, nil, nil, fmt.Errorf("parsing %s in planned sheet: %w", key, err)
			}
			if link.IsValid() {
				links = append(links, link)
			}
		}
		plannedData = append(plannedData, PlannedData{
			Name:        name,
			City:        city,
			State:       state,
			Description: template.HTML(description),
			Status:      status,
			Added:       added,
			Start:       start,
			Links:       links,
		})
	}

	citiesSheet, found := allSheets["citieswithout"]
	if !found {
		return nil, nil, nil, fmt.Errorf("sheet 'citieswithout' not found")
	}
	citiesWithout, err := parseCitiesWithout(citiesSheet)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parsing citieswithout sheet: %w", err)
	}

	return parkrunInfos, plannedData, citiesWithout, nil
}

type SummaryData struct {
	LatestEventId int
	Runners       int
	Volunteers    int
}

func parse_summary_wiki(filePath string) (map[string]SummaryData, error) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("while reading summary wiki file: %w", err)
	}

	summaryData := make(map[string]SummaryData)

	// parse the HTML file
	// 1. find the table
	//    <table class="wikitable sortable">
	// 2. parse the table rows
	// 3. extract columns 0 (event name), column 4 (runners), column 7 (volunteers), column 10 (latest event id)
	// 4. put the data in a map[event name]SummaryData
	//
	// examples of the columns:
	//
	// the event name column looks like this:
	//    <td><a href="/index.php/Allerpark_parkrun" title="Allerpark parkrun">Allerpark</a>
	//    </td>
	//   -> we want to extcat the title attribute ("Allerpark parkrun"), this is the event name
	// the other columns look like this:
	//    <td>48
	//    </td>
	//   -> just extract the content ("48") and parse it as int
	//
	doc, err := html.Parse(strings.NewReader(string(content)))
	if err != nil {
		return nil, fmt.Errorf("while parsing HTML: %w", err)
	}

	var parseTable func(*html.Node)
	parseTable = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "table" {
			// Found the table, now parse rows
			var parseRows func(*html.Node)
			parseRows = func(node *html.Node) {
				if node.Type == html.ElementNode && node.Data == "tr" {
					// Parse table row
					var cols []*html.Node
					for child := node.FirstChild; child != nil; child = child.NextSibling {
						if child.Type == html.ElementNode && (child.Data == "td" || child.Data == "th") {
							cols = append(cols, child)
						}
					}

					if len(cols) >= 11 {
						// Extract event name from column 0
						eventName := extractTitleAttribute(cols[0])
						if eventName == "" {
							return
						}

						// Extract runners from column 4
						runners := extractIntContent(cols[4])

						// Extract volunteers from column 7
						volunteers := extractIntContent(cols[7])

						// Extract latest event id from column 10
						latestEventId := extractIntContent(cols[10])

						summaryData[eventName] = SummaryData{
							LatestEventId: latestEventId,
							Runners:       runners,
							Volunteers:    volunteers,
						}
					}
				}

				for child := node.FirstChild; child != nil; child = child.NextSibling {
					parseRows(child)
				}
			}

			parseRows(n)
			return
		}

		for child := n.FirstChild; child != nil; child = child.NextSibling {
			parseTable(child)
		}
	}

	parseTable(doc)

	return summaryData, nil
}

func extractTitleAttribute(n *html.Node) string {
	var walk func(*html.Node) string
	walk = func(node *html.Node) string {
		if node.Type == html.ElementNode && node.Data == "a" {
			for _, attr := range node.Attr {
				if attr.Key == "title" {
					return strings.TrimSpace(attr.Val)
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if title := walk(child); title != "" {
				return title
			}
		}
		return ""
	}

	return walk(n)
}

func extractIntContent(n *html.Node) int {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			sb.WriteString(node.Data)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}

	walk(n)
	text := strings.TrimSpace(sb.String())
	if text == "" {
		return 0
	}

	var digits strings.Builder
	for _, r := range text {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}

	if digits.Len() == 0 {
		return 0
	}

	v, err := strconv.Atoi(digits.String())
	if err != nil {
		return 0
	}
	return v
}

func sameCalendarDate(a, b time.Time) bool {
	yearA, monthA, dayA := a.Date()
	yearB, monthB, dayB := b.Date()
	return yearA == yearB && monthA == monthB && dayA == dayB
}

func main() {
	dataDir := flag.String("data", "data", "the data directory")
	downloadDir := flag.String("download", ".download", "the download directory")
	outputDir := flag.String("output", ".output", "the output directory")
	configFile := flag.String("config", "config.json", "the config file with Google API key and Sheets ID")
	exportCsvFile := flag.String("export-csv", "", "export CSV file with all parkrun events")
	osmPbfFile := flag.String("osm-pbf", "germany.osm.pbf", "the .osm.pbf file used to look up nearby toilets")
	disableUmami := flag.Bool("disable-umami", false, "disable Umami analytics in generated output")
	noRewrite := flag.Bool("no-rewrite", false, "disable URL rewrite rules in generated output")
	verbose := flag.Bool("verbose", false, "verbose logging")
	check := flag.Bool("check", false, "check mode")
	flag.Parse()

	if !*verbose {
		log.SetOutput(io.Discard)
	}

	now := time.Now()
	fileAge1h := now.Add(-1 * time.Hour)
	fileAge1d := now.Add(-24 * time.Hour)
	fileAge1w := now.Add(-24 * 7 * time.Hour)

	// Saturday, October 3rd, January 1st (German special days)
	isSaturday := now.Weekday() == time.Saturday
	isOctober3rd := now.Day() == 3 && now.Month() == time.October
	isJanuary1st := now.Day() == 1 && now.Month() == time.January
	isParkrunDay := (isSaturday || isOctober3rd || isJanuary1st) && now.Hour() >= 10

	utils.SetDownloadDelay(2 * time.Second)

	data := PathBuilder(*dataDir)
	download := PathBuilder(*downloadDir)
	output := PathBuilder(*outputDir)
	articles, err := loadArticles(data.Path("articles"))
	if err != nil {
		panic(fmt.Errorf("while loading articles: %w", err))
	}

	// fetch data from Google Sheets
	var parkrun_infos map[string]*parkrun.ParkrunInfo
	var citiesWithout []CityWithout
	var plannedDataTermin []*PlannedData
	var plannedDataTest []*PlannedData
	var plannedDataOther []*PlannedData
	var config Config
	if configContent, err := os.ReadFile(*configFile); err != nil {
		panic(fmt.Errorf("while reading config file %s: %v", *configFile, err))
	} else if err := unmarshalConfig(configContent, &config); err != nil {
		panic(fmt.Errorf("while parsing config file %s: %v", *configFile, err))
	} else if googleInfos, planned, cities, err := loadGoogleSheetsData(config.Google.ApiKey, config.Google.SheetsId); err != nil {
		panic(fmt.Errorf("while loading Google Sheets data: %v", err))
	} else {
		parkrun_infos = googleInfos
		citiesWithout = cities
		for _, p := range planned {
			if p.Status == "termin" {
				plannedDataTermin = append(plannedDataTermin, &p)
			} else if p.Status == "test" {
				plannedDataTest = append(plannedDataTest, &p)
			} else {
				plannedDataOther = append(plannedDataOther, &p)
			}
		}
	}
	if *disableUmami {
		config.UmamiWebsiteID = ""
	}

	// fetch parkrun events
	events_json_url := "https://images.parkrun.com/events.json"
	events_json_file := download.Path("parkrun", "events.json.gz")
	if err := utils.DownloadFileIfOlder(events_json_url, events_json_file, fileAge1d); err != nil {
		panic(fmt.Errorf("while downloading %s to %s: %w", events_json_url, events_json_file, err))
	}

	// parse parkrun events (only returns German events!)
	events, err := parkrun.LoadEvents(events_json_file, parkrun_infos, true /* germanOnly */)
	if err != nil {
		panic(fmt.Errorf("loading parkrun events: %w", err))
	}

	// check mode
	if *check {
		log.Printf("CHECKING COURSES")

		for _, event := range events {
			log.Printf("    CHECKING %s", event.Id)

			// check whether the route ID from Google Sheets matches the route ID from the parkrun route page
			course_url := event.CoursePageUrl()
			course_file := download.Path("parkrun", event.Id, "course_page")
			utils.MustDownloadFileIfOlder(course_url, course_file, fileAge1w)
			content, err := os.ReadFile(course_file)
			if err != nil {
				log.Printf("  ERROR reading course page file: %v", err)
				continue
			}
			strContent := string(content)
			routeLink := ""
			// use regex to extract get the full google maps link
			// e.g. 'https://www.google.com/maps/d/embed?mid=1P8MeMOlLX_4sh9iiES6auGwuNE1tgYo&ehbc=2E312F&noprof=1'
			routeLinkRe := `iframe src="(https://www\.google\.com/maps/[^"]+)"`
			re := regexp.MustCompile(routeLinkRe)
			matches := re.FindStringSubmatch(strContent)
			if len(matches) == 2 {
				routeLink = matches[1]
			} else {
				log.Fatalf("  ERROR extracting route link from course page, iframe regex did not match")
			}

			// extract "mid" parameter from the route link
			routeId := ""
			routeIdRe := `mid=([^&]+)`
			re = regexp.MustCompile(routeIdRe)
			matches = re.FindStringSubmatch(routeLink)
			if len(matches) == 2 {
				routeId = matches[1]
			} else {
				log.Fatalf("  ERROR extracting route ID from route link, regex did not match")
			}

			// check if the route ID from the course page matches the route ID from Google Sheets
			if event.GoogleMapsCourseId() != routeId {
				log.Fatalf("  ERROR route ID from course page does not match route ID from Google Sheets!\n    course page route ID: %s\n    Google Sheets route ID: %s\n", routeId, event.GoogleMapsCourseId())
			}

			// check distance between coordinates from Google Sheets and coordinates from the course
			kml_url := event.GoogleMapsCourseKmlUrl()
			kml_file := download.Path("parkrun", event.Id, event.GoogleMapsCourseId())
			utils.MustDownloadFileIfOlder(kml_url, kml_file, now.Add(randomDuration(-24*200*time.Hour, -24*100*time.Hour)))

			if err := event.LoadKML(kml_file); err != nil {
				panic(fmt.Errorf("file parsing %s: %w", kml_file, err))
			}

			if !event.CoordsFromKml.IsValid() {
				log.Fatalf("  ERROR coordinates from KML are not valid, cannot check distance to Google Sheets coordinates")
			} else if !event.Coords.IsValid() {
				log.Fatalf("  ERROR coordinates from Google Sheets are not valid, cannot check distance to KML coordinates")
			} else {
				distance := utils.DistanceMeters(event.Coords, event.CoordsFromKml)
				if distance > 10 {
					log.Fatalf("  ERROR distance between Google Sheets coordinates and KML coordinates is greater than 20m: %f meters\n%f,%f", distance, event.CoordsFromKml.Lat, event.CoordsFromKml.Lon)
				}
			}
		}

		log.Printf("CHECKING LINKS")

		for _, event := range events {
			log.Printf("    CHECKING %s", event.Id)

			// check if all links are valid
			for _, link := range event.Links() {
				if strings.Contains(link.Url, "facebook") {
					// skip facebook links, they often have issues with bots and it's not critical if they are correct
					continue
				}
				if err := utils.CheckLink(link.Url); err != nil {
					log.Printf("  ERROR checking link %s %s: %v", link.Name, link.Url, err)
				}
			}

		}
		return
	}

	// summary wiki file
	summary_wiki_url := "https://wiki.parkrun.com/index.php/Summary_Statistics_By_Event/Germany"
	summary_file := download.Path("parkrun", "summary_wiki")
	if err := utils.DownloadFileIfOlder(summary_wiki_url, summary_file, fileAge1d); err != nil {
		panic(fmt.Errorf("while downloading %s to %s: %w", summary_wiki_url, summary_file, err))
	}
	summary_data, err := parse_summary_wiki(summary_file)
	if err != nil {
		panic(fmt.Errorf("while parsing summary wiki file %s: %w", summary_file, err))
	}
	for eventName, data := range summary_data {
		log.Printf("summary data: %s: latest event id=%d runners=%d volunteers=%d", eventName, data.LatestEventId, data.Runners, data.Volunteers)
	}

	is_latest := make(map[string]struct{})
	latestDate := time.Time{}
	dates := make(map[*parkrun.Event]time.Time)
	for _, event := range events {
		if !event.Archived() && !event.TemporarilyClosed() {
			wiki_file := download.Path("parkrun", event.Id, "wiki")
			if utils.FileExists(wiki_file) {
				if err := event.LoadWiki(wiki_file); err == nil && event.LatestRun != nil {
					if event.LatestRun.Date.After(latestDate) {
						latestDate = event.LatestRun.Date
					}
					if summary, found := summary_data[event.Name]; found {
						if event.LatestRun.Index == summary.LatestEventId && event.LatestRun.RunnerCount == summary.Runners {
							is_latest[event.Name] = struct{}{}
						}
					} else {
						log.Printf("no summary data found for event %s", event.Name)
					}

					dates[event] = event.LatestRun.Date
					// force download if there's something wrong with the numbers
					if event.LatestRun.RunnerCount == 0 {
						dates[event] = time.Time{}
					}
				} else if err != nil {
					if err := os.Remove(wiki_file); err != nil {
						panic(err)
					}
				}
			}
		}
	}
	log.Printf("lastest existing date: %v", latestDate)

	// Pull latest results, force update for all events that are definitely outdated
	for _, event := range events {
		isOutdated := false
		if !event.Archived() && !event.TemporarilyClosed() {
			if date, found := dates[event]; found && (latestDate.After(date) || (isParkrunDay && date.Format("2006-01-02") != now.Format("2006-01-02"))) {
				log.Printf("%s: outdated! date=%v latestafter=%v parkrunday=%v notatparkrunday=%v", event.Id, date, latestDate.After(date), isParkrunDay, date.Format("2006-01-02") != now.Format("2006-01-02"))
				isOutdated = true
			}
			if event.Planned() && isParkrunDay {
				log.Printf("%s: outdated! planned & parkrunday", event.Id)
				isOutdated = true
			}
		}
		if !event.Active() {
			continue
		}
		wiki_url := event.WikiUrl()
		wiki_file := download.Path("parkrun", event.Id, "wiki")
		if _, found := is_latest[event.Name]; found {
			log.Printf("%s: is latest according to summary wiki, no update", event.Id)
		} else if isOutdated {
			if event.Planned() {
				// downloading planned events can fail without problems, so we don't force it and just log errors
				if err := utils.DownloadFileIfOlder(wiki_url, wiki_file, fileAge1h); err != nil {
					log.Printf("while downloading planned event %s to %s: %v", wiki_url, wiki_file, err)
				}
			} else {
				utils.MustDownloadFileIfOlder(wiki_url, wiki_file, fileAge1h)
			}
		} else if event.Planned() {
			// downloading planned events can fail without problems, so we don't force it and just log errors
			if err := utils.DownloadFileIfOlder(wiki_url, wiki_file, fileAge1h); err != nil {
				log.Printf("while downloading planned event %s to %s: %v", wiki_url, wiki_file, err)
			}
		} else {
			utils.MustDownloadFileIfOlder(wiki_url, wiki_file, fileAge1d)
		}
		if err := event.LoadWiki(wiki_file); err != nil {
			log.Printf("while parsing %s: %v", wiki_file, err)
		} else if event.LatestRun != nil && event.LatestRun.Date.After(latestDate) {
			latestDate = event.LatestRun.Date
		}
	}

	// add planned events from main table
	for _, event := range events {
		if event.Planned() {
			// handle planned events from main table
			log.Printf("planned event from main table: %s", event.Name)

			plannedDataTermin = append(plannedDataTermin, plannedDataFromEvent(event))
		}
	}

	// cancellations
	// read & parse
	cancellations_wiki_url := "https://wiki.parkrun.com/index.php/Cancellations/Germany"
	cancellations_file := download.Path("parkrun", "cancellations_wiki")
	if err := utils.DownloadFileIfOlder(cancellations_wiki_url, cancellations_file, fileAge1d); err != nil {
		panic(fmt.Errorf("while downloading %s to %s: %w", cancellations_wiki_url, cancellations_file, err))
	}
	cancellations_data, err := parkrun.ParseCancellationsWiki(cancellations_file)
	if err != nil {
		panic(fmt.Errorf("while parsing cancellations wiki file %s: %w", cancellations_file, err))
	}
	processedCancellations := make(map[string]bool)
	for eventName := range cancellations_data {
		processedCancellations[eventName] = false
	}
	// apply
	for _, event := range events {
		if cancellations, found := cancellations_data[event.Name]; found {
			log.Printf("applying cancellation data from wiki for event %s: %d cancellations", event.Name, len(cancellations))
			event.Cancellations = cancellations
			processedCancellations[event.Name] = true

			// check if latest run is cancelled
			event.IsCancelled = false
			for _, c := range cancellations {
				if sameCalendarDate(c.Date, latestDate) {
					event.IsCancelled = true
					log.Printf("--> event %s is cancelled for latest run on %s", event.Name, latestDate.Format("02.01.2006"))
					break
				}
			}
		}

	}
	// check for cancellations that were not applied (e.g. because the event name from the wiki does not match the event name from the parkrun data)
	for eventName, processed := range processedCancellations {
		if !processed {
			log.Printf("cancellation data from wiki not used for event %s", eventName)
		}
	}

	for _, event := range events {
		event.Current = !event.Archived() && !event.TemporarilyClosed() && event.LatestRun != nil && event.LatestRun.Date.Equal(latestDate)
	}

	// Determine order
	orderedEvents := make([]*parkrun.Event, 0, len(events))
	for _, event := range events {
		event.Order = 0
		if event.Current {
			orderedEvents = append(orderedEvents, event)
		}
	}
	sort.Slice(orderedEvents, func(i, j int) bool {
		return orderedEvents[i].LatestRun.RunnerCount > orderedEvents[j].LatestRun.RunnerCount
	})
	order := 0
	orderStep := 1
	last := 0
	for _, event := range orderedEvents {
		if event.LatestRun.RunnerCount != last {
			order += orderStep
			last = event.LatestRun.RunnerCount
			orderStep = 0
		}
		orderStep += 1
		event.Order = order
	}

	for _, event := range events {
		kml_url := event.GoogleMapsCourseKmlUrl()
		kml_file := download.Path("parkrun", event.Id, event.GoogleMapsCourseId())
		utils.MustDownloadFileIfOlder(kml_url, kml_file, now.Add(randomDuration(-24*200*time.Hour, -24*100*time.Hour)))

		if err := event.LoadKML(kml_file); err != nil {
			panic(fmt.Errorf("file parsing %s: %w", kml_file, err))
		}
	}

	// determine 3 nearby parkruns for each event
	for _, event := range events {
		event.PopulateNearby(events)
	}

	// find nearby toilets for each event from a local OSM PBF extract
	osmEvents := make([]osm.EventTrack, 0, len(events))
	for _, event := range events {
		osmEvents = append(osmEvents, osm.EventTrack{EventID: event.Id, Coord: event.Coords, Tracks: event.Tracks})
	}
	osmNearby, err := osm.LoadNearbyToiletsFromPBF(*osmPbfFile, filepath.Join(*downloadDir, "pbf"), osmEvents)
	if err != nil {
		log.Printf("while loading nearby OSM data from %s: %v", *osmPbfFile, err)
	}
	for _, event := range events {
		event.OSMNearby = osmNearby[event.Id]
	}

	// fetch external assets (blades css, leaflet)

	// renovate: datasource=npm depName=leaflet
	leaflet_version := "1.9.4"

	leaflet_url := PathBuilder(fmt.Sprintf("https://unpkg.com/leaflet@%s", leaflet_version))
	bladescss_url := PathBuilder("https://cdn.jsdelivr.net/npm/@sveti/blades@3/css")

	// download leaflet
	utils.MustDownloadFileIfOlder(leaflet_url.Path("dist/leaflet.js"), download.Path("leaflet", "leaflet.js"), fileAge1w)
	utils.MustDownloadFileIfOlder(leaflet_url.Path("dist/leaflet.css"), download.Path("leaflet", "leaflet.css"), fileAge1w)
	utils.MustDownloadFileIfOlder(leaflet_url.Path("dist/images/marker-icon.png"), download.Path("leaflet", "marker-icon.png"), fileAge1w)
	utils.MustDownloadFileIfOlder(leaflet_url.Path("dist/images/marker-icon-2x.png"), download.Path("leaflet", "marker-icon-2x.png"), fileAge1w)
	utils.MustDownloadFileIfOlder(leaflet_url.Path("dist/images/marker-shadow.png"), download.Path("leaflet", "marker-shadow.png"), fileAge1w)

	// download blades css
	utils.MustDownloadFileIfOlder(bladescss_url.Path("blades.min.css"), download.Path("blades", "blades.css"), fileAge1w)

	// download umami
	if config.UmamiWebsiteID != "" {
		umami_url := "https://cloud.umami.is/script.js"
		utils.MustDownloadFileIfOlder(umami_url, download.Path("umami", "umami.js"), fileAge1w)
	}

	// sortable
	sortable_url := "https://cdn.jsdelivr.net/gh/tofsjonas/sortable@latest/dist"
	utils.MustDownloadFileIfOlder(sortable_url+"/sortable.min.css", download.Path("sortable", "sortable.min.css"), fileAge1w)
	utils.MustDownloadFileIfOlder(sortable_url+"/sortable.min.js", download.Path("sortable", "sortable.min.js"), fileAge1w)

	// dowbnload jquery (needed for datatables)
	jquery_version := "4.0.0"
	jquery_js_url := fmt.Sprintf("https://code.jquery.com/jquery-%s.min.js", jquery_version)
	utils.MustDownloadFileIfOlder(jquery_js_url, download.Path("jquery", "jquery.min.js"), fileAge1w)

	// download datatables
	datatables_version := "2.3.7"
	datatables_css_url := fmt.Sprintf("https://cdn.datatables.net/%s/css/dataTables.dataTables.min.css", datatables_version)
	datatables_js_url := fmt.Sprintf("https://cdn.datatables.net/%s/js/dataTables.min.js", datatables_version)
	utils.MustDownloadFileIfOlder(datatables_css_url, download.Path("datatables", "dataTables.dataTables.min.css"), fileAge1w)
	utils.MustDownloadFileIfOlder(datatables_js_url, download.Path("datatables", "dataTables.min.js"), fileAge1w)
	// patch datatables js to fix conflict with Blades CSS (datatables buttons are
	// styled as Blades CSS buttons which breaks the layout)
	// -> remove '.attr("role","button")' from datatables js
	if content, err := os.ReadFile(download.Path("datatables", "dataTables.min.js")); err != nil {
		panic(fmt.Errorf("while reading datatables js file: %w", err))
	} else {
		patchedContent := string(content)
		patchedContent = strings.ReplaceAll(patchedContent, `.attr("role","button")`, "")
		if err := os.WriteFile(download.Path("datatables", "dataTables.min.js"), []byte(patchedContent), 0644); err != nil {
			panic(fmt.Errorf("while writing patched datatables js file: %w", err))
		}
	}

	// render data
	if err := parkrun.RenderJs(events, download.Path("data.js")); err != nil {
		panic(fmt.Errorf("failed to render data: %v", err))
	}

	umami_js_file := ""
	if config.UmamiWebsiteID != "" {
		umami_js_file = utils.MustCopyHash(download.Path("umami/umami.js"), "umami-HASH.js", *outputDir)
	}

	js_files := make([]string, 0)
	js_files = append(js_files, utils.MustCopyHash(download.Path("data.js"), "data-HASH.js", *outputDir))
	js_files = append(js_files, utils.MustCopyHash(download.Path("leaflet/leaflet.js"), "leaflet-HASH.js", *outputDir))
	js_files = append(js_files, utils.MustCopyHash(download.Path("sortable/sortable.min.js"), "sortable-HASH.js", *outputDir))
	js_files = append(js_files, utils.MustCopyHash(data.Path("static", "main.js"), "main-HASH.js", *outputDir))

	css_files := make([]string, 0)
	css_files = append(css_files, utils.MustCopyHash(download.Path("blades/blades.css"), "blades-HASH.css", *outputDir))
	css_files = append(css_files, utils.MustCopyHash(download.Path("leaflet/leaflet.css"), "leaflet-HASH.css", *outputDir))
	css_files = append(css_files, utils.MustCopyHash(download.Path("sortable/sortable.min.css"), "sortable-HASH.css", *outputDir))
	css_files = append(css_files, utils.MustCopyHash(data.Path("static", "style.css"), "style-HASH.css", *outputDir))
	social_image_file := utils.MustCopyHash(data.Path("static", "social-preview.png"), "images/social-preview-HASH.png", *outputDir)

	utils.MustCopyHash(download.Path("leaflet/marker-icon.png"), "images/marker-icon.png", *outputDir)
	utils.MustCopyHash(download.Path("leaflet/marker-icon-2x.png"), "images/marker-icon-2x.png", *outputDir)
	utils.MustCopyHash(download.Path("leaflet/marker-shadow.png"), "images/marker-shadow.png", *outputDir)
	for _, color := range []string{"red", "green", "grey"} {
		utils.MustCopyHash(data.Path(fmt.Sprintf("static/marker-%s-icon.png", color)), fmt.Sprintf("images/marker-%s-icon.png", color), *outputDir)
		utils.MustCopyHash(data.Path(fmt.Sprintf("static/marker-%s-icon-2x.png", color)), fmt.Sprintf("images/marker-%s-icon-2x.png", color), *outputDir)
	}
	utils.MustCopyHash(data.Path("static", "favicon.ico"), "favicon.ico", *outputDir)
	utils.MustCopyHash(data.Path("static", "favicon.svg"), "favicon.svg", *outputDir)
	mustCreateIndexNow(config.IndexNow, *outputDir)

	// copy images:
	// rescale images from data/images to fit into 256x256 and copy the results to *outputDir/images/parkruns
	imageSourceFolder := data.Path("images")
	if err := copyResizedImages(imageSourceFolder, output.Path("images", "parkruns")); err != nil {
		panic(fmt.Errorf("while copying parkrun images: %w", err))
	}

	// collect images for planned parkruns based on normalized city name
	for _, plannedEvents := range [][]*PlannedData{plannedDataTermin, plannedDataTest, plannedDataOther} {
		for _, event := range plannedEvents {
			normalizedCity := event.NormalizedCity()
			if _, err := os.Stat(output.Path("images", "parkruns", fmt.Sprintf("%s.jpg", normalizedCity))); err == nil {
				event.Image = fmt.Sprintf("images/parkruns/%s.jpg", normalizedCity)
			}
		}
	}

	// render templates to output folder
	active := 0
	planned := 0
	archived := 0
	for _, event := range events {
		if event.Active() {
			active += 1
		} else if event.Planned() {
			planned += 1
		} else {
			archived += 1
		}
	}

	canonical := func(path string) string {
		return fmt.Sprintf("https://%s/%s", config.Domain, path)
	}
	eventURL := func(eventID string) string {
		path := eventID
		if *noRewrite {
			path += ".html"
		}
		return canonical(path)
	}

	renderData := RenderData{
		Config:            &config,
		Event:             nil,
		Events:            events,
		AlphabetEvents:    alphabetEventGroups(events),
		CitiesWithout:     citiesWithout,
		PlannedDataTermin: plannedDataTermin,
		PlannedDataTest:   plannedDataTest,
		PlannedDataOther:  plannedDataOther,
		Article:           nil,
		Articles:          articles,
		ActiveEvents:      active,
		PlannedEvents:     planned,
		ArchivedEvents:    archived,
		UmamiJsFile:       umami_js_file,
		JsFiles:           js_files,
		CssFiles:          css_files,
		Title:             "",
		Description:       "",
		Canonical:         "",
		SocialImage:       fmt.Sprintf("https://%s/%s", config.Domain, social_image_file),
		Nav:               "",
		Timestamp:         now.Format("2006-01-02 15:04:05"),
		NoRewrite:         *noRewrite,
		CanonicalUrls:     nil,
	}

	var latestEventUpdate time.Time
	var latestArticleUpdate time.Time
	for _, event := range events {
		u := event.UpdatedAt()
		if u.After(latestEventUpdate) {
			latestEventUpdate = u
		}
	}
	for _, article := range articles {
		u := article.UpdatedAt
		if u.After(latestArticleUpdate) {
			latestArticleUpdate = u
		}
	}
	formatDate := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format("2006-01-02")
	}

	t := PathBuilder(filepath.Join(*dataDir, "templates"))
	renderData.set("parkrun Deutschland – Alle Standorte & interaktive Karte", "Alle parkrun-Standorte in Deutschland auf einer interaktiven Karte: Strecken, Teilnehmerzahlen, Ergebnisse und Infos zu jedem Event.", canonical(""), formatDate(latestEventUpdate), "map")
	renderData.setStructuredData(
		map[string]interface{}{
			"@type":       "WebSite",
			"@id":         canonical("#website"),
			"name":        "parkrun Deutschland – Alle Standorte & Karte",
			"url":         canonical(""),
			"description": renderData.Description,
			"inLanguage":  "de",
		},
	)
	if err := renderData.render(output.Path("index.html"), t.Path("index.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'index.html': %v", err))
	}
	renderData.set("parkrun Deutschland: Alle Standorte & Teilnehmerzahlen", "Alle parkrun-Standorte in Deutschland mit Ort, Bundesland, letztem Lauf und Teilnehmerzahlen. Jetzt Standorte und Rangliste vergleichen.", canonical("liste.html"), formatDate(latestEventUpdate), "list")
	listItems := make([]map[string]interface{}, 0, len(events))
	for position, event := range events {
		listItems = append(listItems, map[string]interface{}{
			"@type":    "ListItem",
			"position": position + 1,
			"name":     event.FixedName(),
			"url":      eventURL(event.Id),
		})
	}
	renderData.setStructuredData(
		map[string]interface{}{
			"@type":           "ItemList",
			"name":            "Alle parkrun Standorte in Deutschland",
			"numberOfItems":   len(listItems),
			"itemListElement": listItems,
		},
		breadcrumbSchema(
			map[string]string{"name": "Startseite", "url": canonical("")},
			map[string]string{"name": "Alle Standorte"},
		),
	)
	if err := renderData.render(output.Path("liste.html"), t.Path("liste.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'list.html': %v", err))
	}
	renderData.set("parkruns Karte - Info", "Informationen", canonical("info.html"), "", "info")
	renderData.setStructuredData(breadcrumbSchema(
		map[string]string{"name": "Startseite", "url": canonical("")},
		map[string]string{"name": "Info"},
	))
	if err := renderData.render(output.Path("info.html"), t.Path("info.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'info.html': %v", err))
	}
	renderData.set("Geplante parkruns in Deutschland", "Überblick über angekündigte neue parkrun-Standorte in Deutschland mit aktuellem Planungsstand.", canonical("planned.html"), formatDate(latestArticleUpdate), "planned")
	renderData.setStructuredData(breadcrumbSchema(
		map[string]string{"name": "Startseite", "url": canonical("")},
		map[string]string{"name": "Geplante parkruns"},
	))
	if err := renderData.render(output.Path("planned.html"), t.Path("planned.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'planned.html': %v", err))
	}
	renderData.set("parkrun Artikel", "Informative Artikel rund um parkrun", canonical("articles/"), formatDate(latestArticleUpdate), "articles")
	articleItems := make([]map[string]interface{}, 0, len(articles))
	for position, article := range articles {
		articleItems = append(articleItems, map[string]interface{}{
			"@type":    "ListItem",
			"position": position + 1,
			"name":     article.Title,
			"url":      canonical(fmt.Sprintf("articles/%s.html", article.Slug)),
		})
	}
	renderData.setStructuredData(
		map[string]interface{}{
			"@type":           "ItemList",
			"name":            "parkrun Artikel",
			"numberOfItems":   len(articleItems),
			"itemListElement": articleItems,
		},
		breadcrumbSchema(
			map[string]string{"name": "Startseite", "url": canonical("")},
			map[string]string{"name": "Artikel"},
		),
	)
	if err := renderData.render(output.Path("articles", "index.html"), t.Path("articles.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'articles/index.html': %v", err))
	}
	renderData.set("parkruns Karte - Datenschutz", "Datenschutzinformationen", canonical("datenschutz.html"), "", "datenschutz")
	renderData.setStructuredData(breadcrumbSchema(
		map[string]string{"name": "Startseite", "url": canonical("")},
		map[string]string{"name": "Datenschutz"},
	))
	if err := renderData.render(output.Path("datenschutz.html"), t.Path("datenschutz.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'datenschutz.html': %v", err))
	}
	renderData.set("parkruns Karte - Impressum", "Impressum", canonical("impressum.html"), "", "impressum")
	renderData.setStructuredData(breadcrumbSchema(
		map[string]string{"name": "Startseite", "url": canonical("")},
		map[string]string{"name": "Impressum"},
	))
	if err := renderData.render(output.Path("impressum.html"), t.Path("impressum.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering 'impressum.html': %v", err))
	}
	renderData.set("404 - Seite nicht gefunden", "Die angeforderte Seite wurde nicht gefunden.", "", "", "404")
	renderData.StructuredData = ""
	if err := renderData.render(output.Path("404.html"), t.Path("404.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
		panic(fmt.Errorf("while rendering '404.html': %v", err))
	}

	for _, event := range events {
		renderData.Event = event
		title := fmt.Sprintf("%s %s – parkrun mit Streckenkarte & Statistiken", event.FixedName(), event.FixedLocation())
		description := fmt.Sprintf("%s in %s: Streckenkarte, Teilnehmerzahlen, Ergebnisse und alle Infos zum kostenlosen 5km-Lauf.", event.FixedName(), event.FixedLocation())
		file := fmt.Sprintf("%s.html", event.Id)
		canonicalUrl := eventURL(event.Id)
		renderData.set(title, description, canonicalUrl, formatDate(event.UpdatedAt()), "list")
		location := map[string]interface{}{
			"@type":           "PostalAddress",
			"addressLocality": event.FixedLocation(),
			"addressRegion":   event.State(),
			"addressCountry":  "DE",
		}
		place := map[string]interface{}{
			"@type":      "SportsActivityLocation",
			"@id":        canonicalUrl + "#location",
			"name":       event.FixedName(),
			"url":        canonicalUrl,
			"address":    location,
			"sameAs":     event.Url(),
			"areaServed": "Deutschland",
		}
		if event.Coords.IsValid() {
			place["geo"] = map[string]interface{}{
				"@type":     "GeoCoordinates",
				"latitude":  event.Coords.Lat,
				"longitude": event.Coords.Lon,
			}
		}
		schemas := []map[string]interface{}{
			place,
			breadcrumbSchema(
				map[string]string{"name": "Startseite", "url": canonical("")},
				map[string]string{"name": "Alle Standorte", "url": canonical("liste.html")},
				map[string]string{"name": event.FixedName()},
			),
		}
		if event.Active() || event.Planned() {
			schedule := map[string]interface{}{
				"@type":            "Schedule",
				"repeatFrequency":  "P1W",
				"byDay":            "https://schema.org/Saturday",
				"startTime":        "09:00:00",
				"scheduleTimezone": "Europe/Berlin",
			}
			eventSchema := map[string]interface{}{
				"@type":       "Event",
				"@id":         canonicalUrl + "#event",
				"name":        event.FixedName(),
				"description": description,
				"url":         canonicalUrl,
				"location":    map[string]interface{}{"@id": canonicalUrl + "#location"},
				"organizer": map[string]interface{}{
					"@type": "Organization",
					"name":  "parkrun",
					"url":   "https://www.parkrun.com.de/",
				},
				"eventStatus":   "https://schema.org/EventScheduled",
				"eventSchedule": schedule,
			}
			if first, err := time.Parse("02.01.2006", strings.TrimSpace(event.First())); err == nil {
				startDate := first.Format("2006-01-02")
				schedule["startDate"] = startDate
				eventSchema["startDate"] = startDate
			}
			schemas = append(schemas, eventSchema)
		}
		renderData.setStructuredData(schemas...)
		if err := renderData.render(output.Path(file), t.Path("parkrun.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
			panic(fmt.Errorf("while rendering '%s': %v", file, err))
		}
	}

	for _, article := range articles {
		contentTemplate, err := renderData.TemplateStr(string(article.Content))
		if err != nil {
			panic(fmt.Errorf("while parsing article content template for '%s': %v", article.Slug, err))
		}
		var contentBuffer bytes.Buffer
		if err := contentTemplate.Execute(&contentBuffer, renderData); err != nil {
			panic(fmt.Errorf("while executing article content template for '%s': %v", article.Slug, err))
		}
		article.Content = template.HTML(contentBuffer.String())

		renderData.Article = article
		renderData.set(article.Title+" - parkrun Artikel", article.Summary, canonical(fmt.Sprintf("articles/%s.html", article.Slug)), formatDate(article.UpdatedAt), "articles")
		articleSchema := map[string]interface{}{
			"@type":         "Article",
			"@id":           renderData.Canonical + "#article",
			"headline":      article.Title,
			"description":   article.Summary,
			"url":           renderData.Canonical,
			"datePublished": article.Published,
			"inLanguage":    "de",
			"author": map[string]interface{}{
				"@type": "Person",
				"name":  "Florian Pigorsch",
				"url":   "https://florian-pigorsch.de/",
			},
		}
		if article.Updated != "" {
			articleSchema["dateModified"] = article.Updated
		}
		renderData.setStructuredData(
			articleSchema,
			breadcrumbSchema(
				map[string]string{"name": "Startseite", "url": canonical("")},
				map[string]string{"name": "Artikel", "url": canonical("articles/")},
				map[string]string{"name": article.Title},
			),
		)
		if err := renderData.render(output.Path("articles", fmt.Sprintf("%s.html", article.Slug)), t.Path("article.html"), t.Path("header.html"), t.Path("footer.html"), t.Path("tail.html")); err != nil {
			panic(fmt.Errorf("while rendering article '%s': %v", article.Slug, err))
		}

		if err := copyArticleAssets(data.Path("articles", article.Slug), output.Path("articles", article.Slug)); err != nil {
			panic(fmt.Errorf("while copying assets for article '%s': %w", article.Slug, err))
		}
	}

	if err := renderData.writeSitemap(output.Path("sitemap.xml")); err != nil {
		panic(fmt.Errorf("while writing sitemap: %w", err))
	}

	if err := renderData.writeHtaccess(output.Path(".htaccess")); err != nil {
		panic(fmt.Errorf("while writing .htaccess: %w", err))
	}

	if err := renderData.writeRobotsTxt(output.Path("robots.txt")); err != nil {
		panic(fmt.Errorf("while writing robots.txt: %w", err))
	}

	if err := renderData.writeLLMSTxt(output.Path("llms.txt")); err != nil {
		panic(fmt.Errorf("while writing llms.txt: %w", err))
	}

	if err := renderData.writeMarkdownList(output.Path("parkruns.md")); err != nil {
		panic(fmt.Errorf("while writing parkruns.md: %w", err))
	}

	if *exportCsvFile != "" {
		if err := parkrun.ExportCsv(events, *exportCsvFile); err != nil {
			panic(fmt.Errorf("while exporting CSV: %w", err))
		}
	}
}
