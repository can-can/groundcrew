package multica

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

// mcDoc is a document in the answers of Multica.
type mcDoc struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	FolderID      string `json:"folder_id"`
	Visibility    string `json:"visibility"`
	Content       string `json:"content"`
	CreatedByType string `json:"created_by_type"`
	CreatedByID   string `json:"created_by_id"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	Snippet       string `json:"matched_snippet"`
}

type mcDocFolder struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	ParentID string `json:"parent_id"`
}

// docAnswer is a document in an answer to an agent.
type docAnswer struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Folder     string  `json:"folder,omitempty"`
	Visibility string  `json:"visibility"`
	UpdatedAt  string  `json:"updated_at"`
	Match      string  `json:"match,omitempty"`
	Content    *string `json:"content,omitempty"`
}

func (d mcDoc) answer() docAnswer {
	return docAnswer{ID: d.ID, Title: d.Title, Visibility: d.Visibility, UpdatedAt: d.UpdatedAt, Match: d.Snippet}
}

// toolDoc does an operation on the documents of the workspace. An agent sees the private
// documents of a person as with `multica`: Multica looks at who started the run.
func (p *Platform) toolDoc(ctx context.Context, tc *toolClient, args map[string]any) (adapter.ToolResult, error) {
	switch strArg(args, tasktool.ArgAction) {
	case "find":
		return p.toolDocFind(ctx, tc, args)
	case "get":
		doc, err := getDoc(ctx, tc, strArg(args, tasktool.ArgID))
		if err != nil {
			return adapter.ToolResult{}, err
		}
		out := doc.answer()
		out.Content = &doc.Content
		return marshalToolResult(tasktool.Doc, out)
	case "create":
		return p.toolDocCreate(ctx, tc, args)
	case "edit":
		return p.toolDocEdit(ctx, tc, args)
	}
	return adapter.ToolResult{}, adapter.ErrUnsupported
}

func (p *Platform) toolDocFind(ctx context.Context, tc *toolClient, args map[string]any) (adapter.ToolResult, error) {
	limit, _ := intArg(args, tasktool.ArgLimit)
	var list struct {
		Docs    []mcDoc       `json:"docs"`
		Folders []mcDocFolder `json:"folders"`
	}
	out := map[string]any{}
	if query := strings.TrimSpace(strArg(args, tasktool.ArgQuery)); query != "" {
		q := url.Values{"q": {query}}
		if limit > 0 {
			q.Set("limit", strconv.Itoa(limit))
		}
		if _, err := tc.doJSON(ctx, http.MethodGet, "/api/docs/search?"+q.Encode(), nil, nil, &list, ""); err != nil {
			return adapter.ToolResult{}, err
		}
	} else {
		if _, err := tc.doJSON(ctx, http.MethodGet, "/api/docs", nil, nil, &list, ""); err != nil {
			return adapter.ToolResult{}, err
		}
		type folder struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		}
		folders := []folder{}
		for _, f := range list.Folders {
			folders = append(folders, folder{f.ID, folderPath(list.Folders, f.ID)})
		}
		slices.SortFunc(folders, func(a, b folder) int { return cmp.Compare(a.Path, b.Path) })
		out["folders"] = folders
	}
	if limit > 0 && len(list.Docs) > limit {
		list.Docs = list.Docs[:limit]
	}
	docs := []docAnswer{}
	for _, d := range list.Docs {
		a := d.answer()
		a.Folder = folderPath(list.Folders, d.FolderID)
		docs = append(docs, a)
	}
	out["docs"] = docs
	return marshalToolResult(tasktool.Doc, out)
}

// folderPath gives the titles from the top folder to the folder with this ID.
func folderPath(folders []mcDocFolder, id string) string {
	var titles []string
	for range folders { // a folder in itself does not hold the loop
		i := slices.IndexFunc(folders, func(f mcDocFolder) bool { return f.ID == id })
		if i < 0 {
			break
		}
		titles = append(titles, folders[i].Title)
		id = folders[i].ParentID
	}
	slices.Reverse(titles)
	return strings.Join(titles, "/")
}

func docPath(id string) (string, error) {
	low := strings.ToLower(strings.TrimSpace(id))
	if !issueIDRe.MatchString(low) {
		return "", refusedError(fmt.Sprintf("%q is not the ID of a document. Get the ID with gc-task doc find.", id))
	}
	return "/api/docs/" + low, nil
}

func getDoc(ctx context.Context, tc *toolClient, id string) (mcDoc, error) {
	path, err := docPath(id)
	if err != nil {
		return mcDoc{}, err
	}
	// flush: what a person writes at this time is in the text.
	return docRequest(ctx, tc, http.MethodGet, path+"?flush=true", nil, id)
}

func docRequest(ctx context.Context, tc *toolClient, method, path string, in any, id string) (doc mcDoc, err error) {
	status, _, raw, err := tc.doRaw(ctx, method, path, nil, in)
	if err != nil {
		return doc, err
	}
	switch {
	case status == http.StatusNotFound && id != "":
		return doc, refusedError(fmt.Sprintf("There is no document %s in this workspace.", id))
	case status == http.StatusConflict:
		var f struct {
			Code    string `json:"code"`
			Failure struct {
				Reason string `json:"reason"`
			} `json:"failure"`
		}
		if json.Unmarshal(raw, &f) == nil && f.Code == "doc_edit_failed" {
			if f.Failure.Reason == "ambiguous" {
				return doc, refusedError("Nothing changed: the old text is in the document more than one time. Give more of the text around it.")
			}
			return doc, refusedError("Nothing changed: the old text is not in the document. Read the document again with gc-task doc get, and copy the text from it. (A file can end with a new line that the document does not have.)")
		}
		return doc, tc.httpError(status, raw, "")
	case status/100 != 2:
		return doc, tc.httpError(status, raw, "")
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, fmt.Errorf("multica: bad document JSON: %w", err)
	}
	return doc, nil
}

func (p *Platform) toolDocCreate(ctx context.Context, tc *toolClient, args map[string]any) (adapter.ToolResult, error) {
	title, text := strings.TrimSpace(strArg(args, tasktool.ArgTitle)), strArg(args, tasktool.ArgText)
	if title == "" || strings.TrimSpace(text) == "" {
		return adapter.ToolResult{}, refusedError("A document needs a title and a text.")
	}
	// Decision N11: the answer of the first try can be lost, and Multica makes a second
	// document with the same title.
	var list struct {
		Docs []mcDoc `json:"docs"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/docs?scope=all", nil, nil, &list, ""); err != nil {
		return adapter.ToolResult{}, err
	}
	for _, d := range list.Docs {
		at, err := parseTimestamp(d.CreatedAt)
		if err != nil || d.Title != title || d.CreatedByType != "agent" || d.CreatedByID != tc.agentID || p.clock().Sub(at) > answerKept {
			continue
		}
		if have, err := getDoc(ctx, tc, d.ID); err == nil && have.Content == text {
			return marshalToolResult(tasktool.Doc, have.answer())
		}
	}
	body := map[string]any{"title": title, "content": text, "message": strArg(args, tasktool.ArgNote)}
	if folder := strArg(args, tasktool.ArgFolder); folder != "" {
		body["folder_id"] = folder
	}
	doc, err := docRequest(ctx, tc, http.MethodPost, "/api/docs", body, "")
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return marshalToolResult(tasktool.Doc, doc.answer())
}

func (p *Platform) toolDocEdit(ctx context.Context, tc *toolClient, args map[string]any) (adapter.ToolResult, error) {
	id, old, text := strArg(args, tasktool.ArgID), strArg(args, tasktool.ArgOld), strArg(args, tasktool.ArgNew)
	if old == "" {
		return adapter.ToolResult{}, refusedError("Give the text to replace.")
	}
	doc, err := getDoc(ctx, tc, id)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if edited(doc.Content, old, text) {
		return adapter.ToolResult{}, refusedError("Nothing changed: the new text is in the document already, and the old text is not in the document outside of it. If this is a second try, the first try did the change. If not, read the document again with gc-task doc get, and copy the old text from it.")
	}
	path, _ := docPath(id)
	doc, err = docRequest(ctx, tc, http.MethodPost, path+"/edits", map[string]any{
		"edits":   []map[string]any{{"old_text": old, "new_text": text, "replace_all": false}},
		"message": strArg(args, tasktool.ArgNote),
	}, id)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return marshalToolResult(tasktool.Doc, doc.answer())
}

// edited tells if the document can already be as the edit makes it (decision N11). The old
// text can be a part of the new one, for example to add a line after it: a second edit
// then adds the line again. It is not a proof: with a wrong old text, the new text can be
// in the document for another reason. So the agent gets a refusal and looks.
func edited(content, old, text string) bool {
	return text != "" && strings.Contains(content, text) && !strings.Contains(strings.ReplaceAll(content, text, "\x00"), old)
}
