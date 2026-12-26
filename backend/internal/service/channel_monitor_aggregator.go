package service

import (
	"context"
	"fmt"
	"log/slog"
	"math"
)

// 渠道监控聚合层：把 latest + availability 拼成 admin/user 视图所需的 summary / detail。
// 所有方法都遵守"失败仅日志，返回零值"的原则，避免 N+1 查询失败拖垮列表渲染。

var monitorHealthDays = [...]int{monitorAvailability7Days, monitorAvailability15Days, monitorAvailability30Days}

type monitorAvailabilityWindows map[int]map[string]*ChannelMonitorAvailability

// healthWindows applies the gate independently to each overlapping window. A quota
// monitor may still have history from a previous mode; never count it as probes.
func (a monitorAvailabilityWindows) healthWindows(mode, model string, minimum int) []MonitorHealthWindow {
	out := make([]MonitorHealthWindow, 0, len(monitorHealthDays))
	for _, days := range monitorHealthDays {
		w := MonitorHealthWindow{Days: days, Status: "unknown", MinimumSample: minimum}
		if row := a[days][model]; mode != MonitorModeQuota && row != nil {
			w.SampleCount = row.TotalChecks
			pct := row.AvailabilityPct
			if math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 || pct > 100 {
				slog.Error("channel_monitor: invalid availability", "days", days, "model", model, "availability_pct", pct)
			} else if w.SampleCount >= minimum {
				w.Status, w.AvailabilityPct = "known", &pct
			}
		}
		out = append(out, w)
	}
	return out
}

// Legacy fields are non-nullable. Keep every JSON-encodable value unchanged;
// NaN and infinities would otherwise prevent the whole response from encoding.
func (a *ChannelMonitorAvailability) legacyAvailabilityPct() float64 {
	if math.IsNaN(a.AvailabilityPct) || math.IsInf(a.AvailabilityPct, 0) {
		return 0
	}
	return a.AvailabilityPct
}

// BatchMonitorStatusSummary loads latest and each window once for the whole page.
// A failed window does not suppress the other windows or the latest status.
func (s *ChannelMonitorService) BatchMonitorStatusSummary(ctx context.Context, monitors []*ChannelMonitor) map[int64]MonitorStatusSummary {
	ids, _ := collectMonitorIndexes(monitors)
	return s.batchMonitorStatusSummary(ctx, monitors, ids)
}

func (s *ChannelMonitorService) batchMonitorStatusSummary(ctx context.Context, monitors []*ChannelMonitor, ids []int64) map[int64]MonitorStatusSummary {
	out := make(map[int64]MonitorStatusSummary, len(ids))
	if len(ids) == 0 {
		return out
	}
	minimum := s.settingService.GetChannelMonitorHealthMinimumSample(ctx)
	latest := s.batchLatest(ctx, ids)
	availability := make(map[int64]monitorAvailabilityWindows, len(ids))
	for _, days := range monitorHealthDays {
		rows, err := s.repo.ComputeAvailabilityForMonitors(ctx, ids, days)
		if err != nil {
			slog.Warn("channel_monitor: batch compute availability failed", "days", days, "error", err)
			continue
		}
		for id, models := range rows {
			if availability[id] == nil {
				availability[id] = make(monitorAvailabilityWindows, len(monitorHealthDays))
			}
			availability[id][days] = indexAvailabilityByModel(models)
		}
	}
	for _, m := range monitors {
		out[m.ID] = buildStatusSummary(m, indexLatestByModel(latest[m.ID]), availability[m.ID], minimum)
	}
	return out
}

// ListUserView 批量加载 enabled 监控的状态、三个可用率窗口和主模型时间线。
func (s *ChannelMonitorService) ListUserView(ctx context.Context) ([]*UserMonitorView, error) {
	return s.listUserView(ctx, false)
}

// ListUserViewWithQuota 与 ListUserView 相同，但会为每个监控填充公开配额窗口。
// 仅在 channel_monitor_show_quota 开启时调用，避免关闭时触发账号用量查询。
func (s *ChannelMonitorService) ListUserViewWithQuota(ctx context.Context) ([]*UserMonitorView, error) {
	return s.listUserView(ctx, true)
}

func (s *ChannelMonitorService) listUserView(ctx context.Context, withQuota bool) ([]*UserMonitorView, error) {
	monitors, err := s.repo.ListEnabled(ctx)
	if err != nil {
		return nil, fmt.Errorf("list enabled monitors: %w", err)
	}
	if len(monitors) == 0 {
		return []*UserMonitorView{}, nil
	}

	ids, primaryByID := collectMonitorIndexes(monitors)
	summaries := s.batchMonitorStatusSummary(ctx, monitors, ids)
	timelineMap := s.batchTimeline(ctx, ids, primaryByID)

	views := make([]*UserMonitorView, 0, len(monitors))
	for _, m := range monitors {
		view := buildUserViewFromSummary(m, summaries[m.ID], timelineMap[m.ID])
		if withQuota {
			view.QuotaSummary = s.userQuotaWindows(ctx, m)
		}
		views = append(views, view)
	}
	return views, nil
}

// userQuotaWindows 返回 monitor 对应账号的公开配额窗口（5h、7d）。
// 非 quota 模式或用量不可用时返回 nil。
func (s *ChannelMonitorService) userQuotaWindows(ctx context.Context, m *ChannelMonitor) []UserQuotaWindow {
	return publicQuotaWindows(s.GetQuotaSnapshot(ctx, m).QuotaSummary)
}

// publicQuotaWindows 把内部 quota 窗口名映射为公开契约名（five_hour→5h，seven_day→7d），
// 丢弃其它窗口，只保留 window、utilization、resets_at。
func publicQuotaWindows(items []QuotaSummaryItem) []UserQuotaWindow {
	publicNames := map[string]string{"five_hour": "5h", "seven_day": "7d"}
	var out []UserQuotaWindow
	for _, item := range items {
		name, ok := publicNames[item.Window]
		if !ok {
			continue
		}
		var utilization *float64
		if value := item.Utilization; value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) && *value >= 0 && *value <= 100 {
			utilization = value
		}
		out = append(out, UserQuotaWindow{Window: name, Utilization: utilization, ResetsAt: item.ResetsAt})
	}
	return out
}

// collectMonitorIndexes 把 monitors 列表按 ID 展开为聚合查询所需的索引。
func collectMonitorIndexes(monitors []*ChannelMonitor) ([]int64, map[int64]string) {
	ids := make([]int64, 0, len(monitors))
	primaryByID := make(map[int64]string, len(monitors))
	for _, m := range monitors {
		ids = append(ids, m.ID)
		primaryByID[m.ID] = m.PrimaryModel
	}
	return ids, primaryByID
}

// batchLatest 批量取 latest per model，失败仅日志（与现有 BatchMonitorStatusSummary 一致，不阻断列表渲染）。
func (s *ChannelMonitorService) batchLatest(ctx context.Context, ids []int64) map[int64][]*ChannelMonitorLatest {
	latestMap, err := s.repo.ListLatestForMonitorIDs(ctx, ids)
	if err != nil {
		slog.Warn("channel_monitor: user view batch latest failed", "error", err)
		return map[int64][]*ChannelMonitorLatest{}
	}
	return latestMap
}

// batchTimeline 批量取每个 monitor 主模型最近 monitorTimelineMaxPoints 条历史。
func (s *ChannelMonitorService) batchTimeline(
	ctx context.Context,
	ids []int64,
	primaryByID map[int64]string,
) map[int64][]*ChannelMonitorHistoryEntry {
	timelineMap, err := s.repo.ListRecentHistoryForMonitors(ctx, ids, primaryByID, monitorTimelineMaxPoints)
	if err != nil {
		slog.Warn("channel_monitor: user view batch timeline failed", "error", err)
		return map[int64][]*ChannelMonitorHistoryEntry{}
	}
	return timelineMap
}

// GetUserDetail 用户只读视图：单个监控详情（每个模型 7d/15d/30d 可用率与平均延迟）。
// 不暴露 api_key。
func (s *ChannelMonitorService) GetUserDetail(ctx context.Context, id int64) (*UserMonitorDetail, error) {
	return s.getUserDetail(ctx, id, false)
}

// GetUserDetailWithQuota 与 GetUserDetail 相同，但会填充公开配额窗口。
// 仅在 channel_monitor_show_quota 开启时调用。
func (s *ChannelMonitorService) GetUserDetailWithQuota(ctx context.Context, id int64) (*UserMonitorDetail, error) {
	return s.getUserDetail(ctx, id, true)
}

func (s *ChannelMonitorService) getUserDetail(ctx context.Context, id int64, withQuota bool) (*UserMonitorDetail, error) {
	m, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !m.Enabled {
		return nil, ErrChannelMonitorNotFound
	}

	latest, err := s.repo.ListLatestPerModel(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list latest per model: %w", err)
	}
	availMap, err := s.collectAvailabilityWindows(ctx, id)
	if err != nil {
		return nil, err
	}

	models := mergeModelDetails(m, latest, availMap, s.settingService.GetChannelMonitorHealthMinimumSample(ctx))
	detail := &UserMonitorDetail{
		ID:        m.ID,
		Name:      m.Name,
		Provider:  m.Provider,
		GroupName: m.GroupName,
		Models:    models,
	}
	if withQuota {
		detail.QuotaSummary = s.userQuotaWindows(ctx, m)
	}
	return detail, nil
}

// collectAvailabilityWindows 一次性查询 7/15/30 天三个窗口，按模型组织。
func (s *ChannelMonitorService) collectAvailabilityWindows(ctx context.Context, monitorID int64) (monitorAvailabilityWindows, error) {
	out := make(monitorAvailabilityWindows, len(monitorHealthDays))
	for _, w := range monitorHealthDays {
		rows, err := s.repo.ComputeAvailability(ctx, monitorID, w)
		if err != nil {
			return nil, fmt.Errorf("compute availability %dd: %w", w, err)
		}
		out[w] = indexAvailabilityByModel(rows)
	}
	return out, nil
}

// ---------- 纯函数 helper（无 IO，可在 batch / 单 monitor / detail 路径复用）----------

// indexLatestByModel 把 latest 切片按 model 索引（小工具，避免在 hot path 重复写）。
func indexLatestByModel(rows []*ChannelMonitorLatest) map[string]*ChannelMonitorLatest {
	m := make(map[string]*ChannelMonitorLatest, len(rows))
	for _, r := range rows {
		m[r.Model] = r
	}
	return m
}

// indexAvailabilityByModel 把 availability 切片按 model 索引。
func indexAvailabilityByModel(rows []*ChannelMonitorAvailability) map[string]*ChannelMonitorAvailability {
	m := make(map[string]*ChannelMonitorAvailability, len(rows))
	for _, r := range rows {
		m[r.Model] = r
	}
	return m
}

// buildStatusSummary 由 latest + availability 字典构造 MonitorStatusSummary。
// 不做任何 IO，纯组装，便于在 batch 与单 monitor 路径复用。
func buildStatusSummary(m *ChannelMonitor, latestByModel map[string]*ChannelMonitorLatest, avail monitorAvailabilityWindows, minimum int) MonitorStatusSummary {
	primary := m.PrimaryModel
	summary := MonitorStatusSummary{
		HealthWindows: avail.healthWindows(m.Mode, primary, minimum),
		ExtraModels:   make([]ExtraModelStatus, 0, len(m.ExtraModels)),
	}
	if primary != "" {
		if l, ok := latestByModel[primary]; ok {
			summary.PrimaryStatus = l.Status
			summary.PrimaryLatencyMs = l.LatencyMs
			summary.PrimaryPingLatencyMs = l.PingLatencyMs
		}
		if a, ok := avail[monitorAvailability7Days][primary]; ok {
			summary.Availability7d = a.legacyAvailabilityPct()
		}
	}
	for _, model := range m.ExtraModels {
		entry := ExtraModelStatus{Model: model, HealthWindows: avail.healthWindows(m.Mode, model, minimum)}
		if l, ok := latestByModel[model]; ok {
			entry.Status = l.Status
			entry.LatencyMs = l.LatencyMs
		}
		summary.ExtraModels = append(summary.ExtraModels, entry)
	}
	return summary
}

// buildUserViewFromSummary 用预聚合好的 MonitorStatusSummary + timeline 装填 UserMonitorView（无 IO）。
// timelineEntries 可能为空。
func buildUserViewFromSummary(
	m *ChannelMonitor,
	summary MonitorStatusSummary,
	timelineEntries []*ChannelMonitorHistoryEntry,
) *UserMonitorView {
	return &UserMonitorView{
		ID:                   m.ID,
		Name:                 m.Name,
		Provider:             m.Provider,
		GroupName:            m.GroupName,
		PrimaryModel:         m.PrimaryModel,
		PrimaryStatus:        summary.PrimaryStatus,
		PrimaryLatencyMs:     summary.PrimaryLatencyMs,
		Availability7d:       summary.Availability7d,
		PrimaryPingLatencyMs: summary.PrimaryPingLatencyMs,
		HealthWindows:        summary.HealthWindows,
		ExtraModels:          summary.ExtraModels,
		Timeline:             buildTimelinePoints(timelineEntries),
	}
}

// buildTimelinePoints 把 history entry 裁剪为 timeline 点（去除 message/ID/Model，减小响应体）。
func buildTimelinePoints(entries []*ChannelMonitorHistoryEntry) []UserMonitorTimelinePoint {
	out := make([]UserMonitorTimelinePoint, 0, len(entries))
	for _, e := range entries {
		out = append(out, UserMonitorTimelinePoint{
			Status:        e.Status,
			LatencyMs:     e.LatencyMs,
			PingLatencyMs: e.PingLatencyMs,
			CheckedAt:     e.CheckedAt,
		})
	}
	return out
}

// mergeModelDetails 合并 latest + availability 三个窗口为 ModelDetail 列表。
// 复用 indexLatestByModel，避免在多处重复写 build map 逻辑。
func mergeModelDetails(
	m *ChannelMonitor,
	latest []*ChannelMonitorLatest,
	availMap monitorAvailabilityWindows,
	minimum int,
) []ModelDetail {
	all := append([]string{m.PrimaryModel}, m.ExtraModels...)
	latestByModel := indexLatestByModel(latest)
	out := make([]ModelDetail, 0, len(all))
	for _, model := range all {
		d := ModelDetail{Model: model, HealthWindows: availMap.healthWindows(m.Mode, model, minimum)}
		if l, ok := latestByModel[model]; ok {
			d.LatestStatus = l.Status
			d.LatestLatencyMs = l.LatencyMs
		}
		if a, ok := availMap[monitorAvailability7Days][model]; ok {
			d.Availability7d = a.legacyAvailabilityPct()
			d.AvgLatency7dMs = a.AvgLatencyMs
		}
		if a, ok := availMap[monitorAvailability15Days][model]; ok {
			d.Availability15d = a.legacyAvailabilityPct()
		}
		if a, ok := availMap[monitorAvailability30Days][model]; ok {
			d.Availability30d = a.legacyAvailabilityPct()
		}
		out = append(out, d)
	}
	return out
}
