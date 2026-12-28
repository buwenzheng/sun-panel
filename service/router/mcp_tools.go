package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"sun-panel/biz"
	"sun-panel/global"
	"sun-panel/lib/docker"
	"sun-panel/lib/monitor"
	"sun-panel/models"
	"sun-panel/models/datatype"

	"github.com/docker/docker/api/types/container"
	"gorm.io/gorm"
)

// MCP tools for managing the sun-panel navigation board (groups / cards / docker).

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	handler     func(ctx context.Context, args json.RawMessage) (any, error)
}

func mcpSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpStr(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func mcpInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func mcpBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func mcpObj(desc string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "description": desc, "properties": props}
}

var mcpTools = []mcpTool{
	{
		Name:        "panel_list_groups",
		Description: "List navigation groups (id, title, icon, sort, card count).",
		InputSchema: mcpSchema(map[string]any{}),
		handler:     mcpListGroups,
	},
	{
		Name:        "panel_list_items",
		Description: "List navigation cards. Optionally filter by group_id, group (title or only_name) or keyword (matches title/url).",
		InputSchema: mcpSchema(map[string]any{
			"group_id": mcpInt("group id filter"),
			"group":    mcpStr("group title or only_name filter"),
			"keyword":  mcpStr("substring filter on title / url"),
		}),
		handler: mcpListItems,
	},
	{
		Name:        "panel_add_item",
		Description: "Add a navigation card to a group. card_type: 1=normal url card (default), 2=docker container card, 3=built-in app card.",
		InputSchema: mcpSchema(map[string]any{
			"title":            mcpStr("card title"),
			"url":              mcpStr("default address"),
			"lan_url":          mcpStr("lan address"),
			"group_id":         mcpInt("target group id (defaults to first group)"),
			"group":            mcpStr("target group title or only_name (alternative to group_id)"),
			"icon":             mcpStr("http(s) image url, or an iconify name like 'mdi:home'"),
			"icon_text":        mcpStr("single character / short text icon"),
			"card_type":        mcpInt("1=normal (default), 2=docker, 3=builtin app"),
			"description":      mcpStr("short description"),
			"open_method":      mcpInt("1=current tab, 2=new tab (default), 3=iframe modal"),
			"only_name":        mcpStr("unique key for the card (optional)"),
			"sort":             mcpInt("sort weight, smaller first"),
			"background_color": mcpStr("icon background color, e.g. '#2a2a2a6b'"),
			"expand_param": mcpObj("extra params, e.g. docker: {containerName}, builtin: {systemAppName}", map[string]any{
				"containerName": mcpStr("docker card: container name"),
				"systemAppName": mcpStr("builtin card: built-in app name"),
			}),
		}, "title"),
		handler: mcpAddItem,
	},
	{
		Name:        "panel_update_item",
		Description: "Update fields of an existing card. Only the provided fields change.",
		InputSchema: mcpSchema(map[string]any{
			"id":               mcpInt("card id"),
			"title":            mcpStr("new title"),
			"url":              mcpStr("new default address"),
			"lan_url":          mcpStr("new lan address"),
			"group_id":         mcpInt("move to group id"),
			"icon":             mcpStr("http(s) image url or iconify name"),
			"icon_text":        mcpStr("text icon"),
			"card_type":        mcpInt("1=normal, 2=docker, 3=builtin app"),
			"description":      mcpStr("description"),
			"open_method":      mcpInt("1=current tab, 2=new tab, 3=iframe modal"),
			"only_name":        mcpStr("unique key"),
			"sort":             mcpInt("sort weight"),
			"background_color": mcpStr("icon background color"),
			"expand_param":     mcpObj("extra params merged into existing", map[string]any{}),
		}, "id"),
		handler: mcpUpdateItem,
	},
	{
		Name:        "panel_delete_item",
		Description: "Delete a card by id.",
		InputSchema: mcpSchema(map[string]any{
			"id": mcpInt("card id"),
		}, "id"),
		handler: mcpDeleteItem,
	},
	{
		Name:        "panel_create_group",
		Description: "Create a navigation group.",
		InputSchema: mcpSchema(map[string]any{
			"title":             mcpStr("group title"),
			"icon":              mcpStr("iconify name, e.g. 'material-symbols:ad-group-outline'"),
			"only_name":         mcpStr("unique key"),
			"description":       mcpStr("description"),
			"sort":              mcpInt("sort weight"),
			"public_visit_hide": mcpBool("hide in public visit mode"),
		}, "title"),
		handler: mcpCreateGroup,
	},
	{
		Name:        "panel_update_group",
		Description: "Update fields of a group.",
		InputSchema: mcpSchema(map[string]any{
			"id":                mcpInt("group id"),
			"title":             mcpStr("new title"),
			"icon":              mcpStr("iconify name"),
			"only_name":         mcpStr("unique key"),
			"description":       mcpStr("description"),
			"sort":              mcpInt("sort weight"),
			"public_visit_hide": mcpBool("hide in public visit mode"),
		}, "id"),
		handler: mcpUpdateGroup,
	},
	{
		Name:        "panel_delete_group",
		Description: "Delete a group. Refuses if the group still has cards unless force=true. The last remaining group cannot be deleted.",
		InputSchema: mcpSchema(map[string]any{
			"id":    mcpInt("group id"),
			"force": mcpBool("also delete the cards inside the group"),
		}, "id"),
		handler: mcpDeleteGroup,
	},
	{
		Name:        "panel_system_status",
		Description: "Get NAS system status: CPU usage, memory and disk usage.",
		InputSchema: mcpSchema(map[string]any{}),
		handler:     mcpSystemStatus,
	},
	{
		Name:        "docker_list_containers",
		Description: "List docker containers with state, status and ports.",
		InputSchema: mcpSchema(map[string]any{
			"all": mcpBool("include stopped containers (default true)"),
		}),
		handler: mcpDockerList,
	},
	{
		Name:        "docker_container_action",
		Description: "Start, stop or restart a docker container by name or id.",
		InputSchema: mcpSchema(map[string]any{
			"container": mcpStr("container name or id (prefix ok)"),
			"action":    mcpStr("start | stop | restart"),
		}, "container", "action"),
		handler: mcpDockerAction,
	},
}

func mcpToolDefs() []mcpTool {
	return mcpTools
}

func findMCPTool(name string) *mcpTool {
	for i := range mcpTools {
		if mcpTools[i].Name == name {
			return &mcpTools[i]
		}
	}
	return nil
}

// ---------- helpers ----------

func mcpArgs(raw json.RawMessage, out any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func mcpOwner() (models.User, error) {
	var u models.User
	if err := global.Db.Where("role = ?", 1).Order("id").First(&u).Error; err != nil {
		return u, fmt.Errorf("admin user not found: %w", err)
	}
	return u, nil
}

func mcpResolveGroupID(userID uint, groupID int, group string) (int, error) {
	var g models.ItemIconGroup
	switch {
	case groupID > 0:
		if err := global.Db.Where("id = ? AND user_id = ?", groupID, userID).First(&g).Error; err != nil {
			return 0, fmt.Errorf("group_id %d not found", groupID)
		}
	case group != "":
		if err := global.Db.Where("user_id = ? AND (title = ? OR only_name = ?)", userID, group, group).Order("sort, created_at").First(&g).Error; err != nil {
			return 0, fmt.Errorf("group %q not found", group)
		}
	default:
		if err := global.Db.Where("user_id = ?", userID).Order("sort, created_at").First(&g).Error; err != nil {
			return 0, errors.New("no group exists, create one with panel_create_group first")
		}
	}
	return int(g.ID), nil
}

func mcpBuildIcon(icon, text, bgColor string) datatype.ItemIconIconInfo {
	c := datatype.ItemIconIconInfo{BackgroundColor: bgColor}
	switch {
	case strings.HasPrefix(icon, "http://") || strings.HasPrefix(icon, "https://"):
		c.ItemType = 2
		c.Src = icon
		c.Text = text
	case text != "":
		c.ItemType = 1
		c.Text = text
	case strings.Contains(icon, ":"):
		c.ItemType = 3
		c.Text = icon
	case icon != "":
		c.ItemType = 1
		c.Text = icon
	}
	return c
}

type mcpItemOut struct {
	ID              uint                      `json:"id"`
	Title           string                    `json:"title"`
	CardType        int                       `json:"cardType"`
	GroupID         int                       `json:"groupId"`
	GroupTitle      string                    `json:"groupTitle,omitempty"`
	URL             string                    `json:"url,omitempty"`
	LanURL          string                    `json:"lanUrl,omitempty"`
	Description     string                    `json:"description,omitempty"`
	OpenMethod      int                       `json:"openMethod"`
	Sort            int                       `json:"sort"`
	OnlyName        string                    `json:"onlyName,omitempty"`
	Icon            datatype.ItemIconIconInfo `json:"icon"`
	ExpandParam     map[string]any            `json:"expandParam,omitempty"`
	BackgroundColor string                    `json:"backgroundColor,omitempty"`
}

func mcpItemOutFrom(m models.ItemIcon, groupTitle string) mcpItemOut {
	var icon datatype.ItemIconIconInfo
	if m.IconJson != "" {
		_ = json.Unmarshal([]byte(m.IconJson), &icon)
	}
	var ep map[string]any
	if m.ExpandParam != "" {
		_ = json.Unmarshal([]byte(m.ExpandParam), &ep)
	}
	return mcpItemOut{
		ID:              m.ID,
		Title:           m.Title,
		CardType:        m.CardType,
		GroupID:         m.ItemIconGroupId,
		GroupTitle:      groupTitle,
		URL:             m.Url,
		LanURL:          m.LanUrl,
		Description:     m.Description,
		OpenMethod:      m.OpenMethod,
		Sort:            m.Sort,
		OnlyName:        m.OnlyName,
		Icon:            icon,
		ExpandParam:     ep,
		BackgroundColor: m.BackgroundColor,
	}
}

// ---------- tools ----------

func mcpListGroups(ctx context.Context, args json.RawMessage) (any, error) {
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	var groups []models.ItemIconGroup
	if err := global.Db.Order("sort, created_at").Where("user_id = ?", u.ID).Find(&groups).Error; err != nil {
		return nil, err
	}
	type groupOut struct {
		ID              uint   `json:"id"`
		Title           string `json:"title"`
		OnlyName        string `json:"onlyName,omitempty"`
		Icon            string `json:"icon,omitempty"`
		Sort            int    `json:"sort"`
		PublicVisitHide bool   `json:"publicVisitHide"`
		ItemCount       int64  `json:"itemCount"`
	}
	out := make([]groupOut, 0, len(groups))
	for _, g := range groups {
		var cnt int64
		global.Db.Model(&models.ItemIcon{}).Where("item_icon_group_id = ? AND user_id = ?", g.ID, u.ID).Count(&cnt)
		out = append(out, groupOut{
			ID:              g.ID,
			Title:           g.Title,
			OnlyName:        g.OnlyName,
			Icon:            g.Icon,
			Sort:            g.Sort,
			PublicVisitHide: g.PublicVisitHide == 1,
			ItemCount:       cnt,
		})
	}
	return map[string]any{"groups": out}, nil
}

func mcpListItems(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		GroupID int    `json:"group_id"`
		Group   string `json:"group"`
		Keyword string `json:"keyword"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}

	q := global.Db.Model(&models.ItemIcon{}).Where("user_id = ?", u.ID)
	if a.GroupID > 0 {
		q = q.Where("item_icon_group_id = ?", a.GroupID)
	} else if a.Group != "" {
		gid, err := mcpResolveGroupID(u.ID, 0, a.Group)
		if err != nil {
			return nil, err
		}
		q = q.Where("item_icon_group_id = ?", gid)
	}
	if kw := strings.TrimSpace(a.Keyword); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("title LIKE ? OR url LIKE ? OR lan_url LIKE ?", like, like, like)
	}
	var items []models.ItemIcon
	if err := q.Order("item_icon_group_id, sort, created_at").Find(&items).Error; err != nil {
		return nil, err
	}

	var groups []models.ItemIconGroup
	global.Db.Where("user_id = ?", u.ID).Find(&groups)
	titleOf := map[int]string{}
	for _, g := range groups {
		titleOf[int(g.ID)] = g.Title
	}

	out := make([]mcpItemOut, 0, len(items))
	for _, it := range items {
		out = append(out, mcpItemOutFrom(it, titleOf[it.ItemIconGroupId]))
	}
	return map[string]any{"items": out}, nil
}

func mcpAddItem(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Title           string         `json:"title"`
		URL             string         `json:"url"`
		LanURL          string         `json:"lan_url"`
		GroupID         int            `json:"group_id"`
		Group           string         `json:"group"`
		Icon            string         `json:"icon"`
		IconText        string         `json:"icon_text"`
		CardType        int            `json:"card_type"`
		Description     string         `json:"description"`
		OpenMethod      int            `json:"open_method"`
		OnlyName        string         `json:"only_name"`
		Sort            *int           `json:"sort"`
		BackgroundColor string         `json:"background_color"`
		ExpandParam     map[string]any `json:"expand_param"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	a.Title = strings.TrimSpace(a.Title)
	if a.Title == "" {
		return nil, errors.New("title is required")
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	gid, err := mcpResolveGroupID(u.ID, a.GroupID, a.Group)
	if err != nil {
		return nil, err
	}
	cardType := a.CardType
	if cardType == 0 {
		cardType = 1
	}
	openMethod := a.OpenMethod
	if openMethod == 0 {
		openMethod = 2
	}
	expand := ""
	if len(a.ExpandParam) > 0 {
		if b, err := json.Marshal(a.ExpandParam); err == nil {
			expand = string(b)
		}
	}
	m := models.ItemIcon{
		Title:           a.Title,
		Url:             a.URL,
		LanUrl:          a.LanURL,
		Description:     a.Description,
		CardType:        cardType,
		OpenMethod:      openMethod,
		OnlyName:        a.OnlyName,
		ItemIconGroupId: gid,
		BackgroundColor: a.BackgroundColor,
		ExpandParam:     expand,
		Icon:            mcpBuildIcon(a.Icon, a.IconText, a.BackgroundColor),
	}
	res, err := biz.Item.Edit(u.ID, m)
	if err != nil {
		return nil, err
	}
	if a.Sort != nil {
		global.Db.Model(&models.ItemIcon{}).Where("id = ? AND user_id = ?", res.ID, u.ID).Update("sort", *a.Sort)
		res.Sort = *a.Sort
	}
	var g models.ItemIconGroup
	global.Db.Where("id = ?", gid).First(&g)
	return mcpItemOutFrom(res, g.Title), nil
}

func mcpUpdateItem(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		ID              uint           `json:"id"`
		Title           *string        `json:"title"`
		URL             *string        `json:"url"`
		LanURL          *string        `json:"lan_url"`
		GroupID         *int           `json:"group_id"`
		Icon            *string        `json:"icon"`
		IconText        *string        `json:"icon_text"`
		CardType        *int           `json:"card_type"`
		Description     *string        `json:"description"`
		OpenMethod      *int           `json:"open_method"`
		OnlyName        *string        `json:"only_name"`
		Sort            *int           `json:"sort"`
		BackgroundColor *string        `json:"background_color"`
		ExpandParam     map[string]any `json:"expand_param"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == 0 {
		return nil, errors.New("id is required")
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	var item models.ItemIcon
	if err := global.Db.Where("id = ? AND user_id = ?", a.ID, u.ID).First(&item).Error; err != nil {
		return nil, fmt.Errorf("item %d not found", a.ID)
	}
	// Icon is derived from IconJson (gorm:"-"), reload it or Edit would wipe it.
	if item.IconJson != "" {
		_ = json.Unmarshal([]byte(item.IconJson), &item.Icon)
	}
	if a.Title != nil {
		item.Title = *a.Title
	}
	if a.URL != nil {
		item.Url = *a.URL
	}
	if a.LanURL != nil {
		item.LanUrl = *a.LanURL
	}
	if a.Description != nil {
		item.Description = *a.Description
	}
	if a.OpenMethod != nil {
		item.OpenMethod = *a.OpenMethod
	}
	if a.OnlyName != nil {
		item.OnlyName = *a.OnlyName
	}
	if a.CardType != nil {
		item.CardType = *a.CardType
	}
	if a.BackgroundColor != nil {
		item.BackgroundColor = *a.BackgroundColor
		if a.Icon == nil && a.IconText == nil {
			item.Icon.BackgroundColor = *a.BackgroundColor
		}
	}
	if a.GroupID != nil {
		if _, err := mcpResolveGroupID(u.ID, *a.GroupID, ""); err != nil {
			return nil, err
		}
		item.ItemIconGroupId = *a.GroupID
	}
	if a.Icon != nil || a.IconText != nil {
		icon := a.Icon
		if icon == nil {
			icon = new(string)
		}
		iconText := a.IconText
		if iconText == nil {
			iconText = new(string)
		}
		bg := item.BackgroundColor
		if a.BackgroundColor != nil {
			bg = *a.BackgroundColor
		}
		item.Icon = mcpBuildIcon(*icon, *iconText, bg)
	}
	if a.ExpandParam != nil {
		existing := map[string]any{}
		if item.ExpandParam != "" {
			_ = json.Unmarshal([]byte(item.ExpandParam), &existing)
		}
		for k, v := range a.ExpandParam {
			existing[k] = v
		}
		if b, err := json.Marshal(existing); err == nil {
			item.ExpandParam = string(b)
		}
	}

	res, err := biz.Item.Edit(u.ID, item)
	if err != nil {
		return nil, err
	}
	if a.Sort != nil {
		global.Db.Model(&models.ItemIcon{}).Where("id = ? AND user_id = ?", res.ID, u.ID).Update("sort", *a.Sort)
		res.Sort = *a.Sort
	}
	var g models.ItemIconGroup
	global.Db.Where("id = ?", res.ItemIconGroupId).First(&g)
	return mcpItemOutFrom(res, g.Title), nil
}

func mcpDeleteItem(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		ID uint `json:"id"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == 0 {
		return nil, errors.New("id is required")
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	tx := global.Db.Delete(&models.ItemIcon{}, "id = ? AND user_id = ?", a.ID, u.ID)
	if tx.Error != nil {
		return nil, tx.Error
	}
	if tx.RowsAffected == 0 {
		return nil, fmt.Errorf("item %d not found", a.ID)
	}
	return map[string]any{"deleted": a.ID}, nil
}

func mcpCreateGroup(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Title           string `json:"title"`
		Icon            string `json:"icon"`
		OnlyName        string `json:"only_name"`
		Description     string `json:"description"`
		Sort            *int   `json:"sort"`
		PublicVisitHide bool   `json:"public_visit_hide"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	a.Title = strings.TrimSpace(a.Title)
	if a.Title == "" {
		return nil, errors.New("title is required")
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	pvh := 0
	if a.PublicVisitHide {
		pvh = 1
	}
	g := models.ItemIconGroup{
		Title:           a.Title,
		Icon:            a.Icon,
		OnlyName:        a.OnlyName,
		Description:     a.Description,
		PublicVisitHide: pvh,
	}
	res, err := biz.ItemGroup.Edit(u.ID, g)
	if err != nil {
		return nil, err
	}
	if a.Sort != nil {
		global.Db.Model(&models.ItemIconGroup{}).Where("id = ? AND user_id = ?", res.ID, u.ID).Update("sort", *a.Sort)
		res.Sort = *a.Sort
	}
	return map[string]any{"id": res.ID, "title": res.Title, "icon": res.Icon, "sort": res.Sort}, nil
}

func mcpUpdateGroup(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		ID              uint    `json:"id"`
		Title           *string `json:"title"`
		Icon            *string `json:"icon"`
		OnlyName        *string `json:"only_name"`
		Description     *string `json:"description"`
		Sort            *int    `json:"sort"`
		PublicVisitHide *bool   `json:"public_visit_hide"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == 0 {
		return nil, errors.New("id is required")
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	var g models.ItemIconGroup
	if err := global.Db.Where("id = ? AND user_id = ?", a.ID, u.ID).First(&g).Error; err != nil {
		return nil, fmt.Errorf("group %d not found", a.ID)
	}
	if a.Title != nil {
		g.Title = *a.Title
	}
	if a.Icon != nil {
		g.Icon = *a.Icon
	}
	if a.OnlyName != nil {
		g.OnlyName = *a.OnlyName
	}
	if a.Description != nil {
		g.Description = *a.Description
	}
	if a.PublicVisitHide != nil {
		if *a.PublicVisitHide {
			g.PublicVisitHide = 1
		} else {
			g.PublicVisitHide = 0
		}
	}
	res, err := biz.ItemGroup.Edit(u.ID, g)
	if err != nil {
		return nil, err
	}
	if a.Sort != nil {
		global.Db.Model(&models.ItemIconGroup{}).Where("id = ? AND user_id = ?", res.ID, u.ID).Update("sort", *a.Sort)
		res.Sort = *a.Sort
	}
	return map[string]any{"id": res.ID, "title": res.Title, "icon": res.Icon, "sort": res.Sort}, nil
}

func mcpDeleteGroup(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		ID    uint `json:"id"`
		Force bool `json:"force"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == 0 {
		return nil, errors.New("id is required")
	}
	u, err := mcpOwner()
	if err != nil {
		return nil, err
	}
	var total int64
	global.Db.Model(&models.ItemIconGroup{}).Where("user_id = ?", u.ID).Count(&total)
	if total <= 1 {
		return nil, errors.New("at least one group must be kept")
	}
	var group models.ItemIconGroup
	if err := global.Db.Where("id = ? AND user_id = ?", a.ID, u.ID).First(&group).Error; err != nil {
		return nil, fmt.Errorf("group %d not found", a.ID)
	}
	var itemCount int64
	global.Db.Model(&models.ItemIcon{}).Where("item_icon_group_id = ? AND user_id = ?", a.ID, u.ID).Count(&itemCount)
	if itemCount > 0 && !a.Force {
		return nil, fmt.Errorf("group %d still has %d item(s); pass force=true to delete them too", a.ID, itemCount)
	}
	err = global.Db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&models.ItemIconGroup{}, "id = ? AND user_id = ?", a.ID, u.ID).Error; err != nil {
			return err
		}
		m := models.ItemIcon{}
		return m.DeleteByItemIconGroupIds(tx, u.ID, []uint{a.ID})
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted_group": a.ID, "deleted_items": itemCount}, nil
}

func mcpSystemStatus(ctx context.Context, args json.RawMessage) (any, error) {
	cpuInfo, err := monitor.GetCPUInfo()
	if err != nil {
		return nil, err
	}
	memInfo, err := monitor.GetMemoryInfo()
	if err != nil {
		return nil, err
	}
	disks, err := monitor.GetDiskInfo()
	if err != nil {
		return nil, err
	}
	avg := 0.0
	for _, v := range cpuInfo.Usages {
		avg += v
	}
	if len(cpuInfo.Usages) > 0 {
		avg /= float64(len(cpuInfo.Usages))
	}
	return map[string]any{
		"cpu": map[string]any{
			"model":       cpuInfo.Model,
			"cores":       cpuInfo.CPUNum,
			"usageAvgPct": avg,
		},
		"memory": memInfo,
		"disks":  disks,
	}, nil
}

func mcpDockerList(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		All *bool `json:"all"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	all := true
	if a.All != nil {
		all = *a.All
	}
	cli, err := docker.NewDockerClient()
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, err := cli.ContainerList(cctx, container.ListOptions{All: all})
	if err != nil {
		return nil, err
	}
	type portOut struct {
		Private uint16 `json:"private"`
		Public  uint16 `json:"public,omitempty"`
		Type    string `json:"type"`
	}
	type containerOut struct {
		ID     string    `json:"id"`
		Name   string    `json:"name"`
		Image  string    `json:"image"`
		State  string    `json:"state"`
		Status string    `json:"status"`
		Ports  []portOut `json:"ports,omitempty"`
	}
	out := make([]containerOut, 0, len(list))
	for _, c := range list {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		id := c.ID
		if len(id) > 12 {
			id = id[:12]
		}
		ports := make([]portOut, 0, len(c.Ports))
		for _, p := range c.Ports {
			ports = append(ports, portOut{Private: p.PrivatePort, Public: p.PublicPort, Type: p.Type})
		}
		out = append(out, containerOut{ID: id, Name: name, Image: c.Image, State: c.State, Status: c.Status, Ports: ports})
	}
	return map[string]any{"containers": out}, nil
}

func mcpDockerAction(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Container string `json:"container"`
		Action    string `json:"action"`
	}
	if err := mcpArgs(args, &a); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(a.Container)
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if name == "" {
		return nil, errors.New("container is required")
	}
	switch action {
	case "start", "stop", "restart":
	default:
		return nil, fmt.Errorf("unknown action %q (use start|stop|restart)", a.Action)
	}

	cli, err := docker.NewDockerClient()
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	list, err := cli.ContainerList(cctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	id := ""
	for _, c := range list {
		for _, n := range c.Names {
			if strings.TrimPrefix(n, "/") == name {
				id = c.ID
			}
		}
		if id != "" {
			break
		}
	}
	if id == "" {
		for _, c := range list {
			if strings.HasPrefix(c.ID, name) {
				id = c.ID
				break
			}
		}
	}
	if id == "" {
		return nil, fmt.Errorf("container %q not found", name)
	}

	switch action {
	case "start":
		err = cli.ContainerStart(cctx, id, container.StartOptions{})
	case "stop":
		err = cli.ContainerStop(cctx, id, container.StopOptions{})
	case "restart":
		err = cli.ContainerRestart(cctx, id, container.StopOptions{})
	}
	if err != nil {
		return nil, err
	}
	insp, err := cli.ContainerInspect(cctx, id)
	if err != nil {
		return map[string]any{"container": name, "action": action, "ok": true}, nil
	}
	return map[string]any{
		"container": name,
		"action":    action,
		"state":     insp.State.Status,
		"running":   insp.State.Running,
	}, nil
}
