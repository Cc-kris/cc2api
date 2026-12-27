package service

import (
	"context"
	"database/sql"
	"time"
)

// opsRepoMock is a test-only OpsRepository implementation with optional function hooks.
type opsRepoMock struct {
	InsertErrorLogFn                 func(ctx context.Context, input *OpsInsertErrorLogInput) (int64, error)
	BatchInsertErrorLogsFn           func(ctx context.Context, inputs []*OpsInsertErrorLogInput) (int64, error)
	ListUnifiedErrorsFn              func(ctx context.Context, filter *OpsUnifiedErrorListFilter) (*OpsUnifiedErrorList, error)
	ListUnifiedErrorsForAIAnalysisFn func(ctx context.Context, filter *OpsUnifiedErrorListFilter, maxSamples int) (*OpsUnifiedErrorList, error)
	CreateAIAnalysisTaskIfAllowedFn  func(ctx context.Context, input *OpsAIAnalysisTaskCreateInput, maxActive int) (*OpsAIAnalysisTask, OpsAIAnalysisTaskCreateResult, error)
	ClaimNextAIAnalysisTaskFn        func(ctx context.Context) (*OpsAIAnalysisTask, error)
	UpdateAIAnalysisTaskFn           func(ctx context.Context, taskID int64, update *OpsAIAnalysisTaskUpdate) (*OpsAIAnalysisTask, error)
	GetAIAnalysisTaskFn              func(ctx context.Context, taskID int64) (*OpsAIAnalysisTask, error)
	GetAIAnalysisReportFn            func(ctx context.Context, taskID int64) (*OpsAIAnalysisReport, error)
	UpdateAIAnalysisReportFeedbackFn func(ctx context.Context, input *OpsAIAnalysisFeedbackInput) (*OpsAIAnalysisReport, error)
	GetLatestAutoAIAnalysisTaskFn    func(ctx context.Context) (*OpsAIAnalysisTask, error)
	ListAIAnalysisTasksFn            func(ctx context.Context, limit int) ([]*OpsAIAnalysisTask, error)
	ListAIAnalysisReportHistoryFn    func(ctx context.Context, limit int) ([]*OpsAIAnalysisReportHistoryItem, error)
	GetErrorLogByIDFn                func(ctx context.Context, id int64) (*OpsErrorLogDetail, error)
	GetUserErrorLogByIDFn            func(ctx context.Context, userID, id int64) (*OpsErrorLogDetail, error)
	BatchInsertSystemLogsFn          func(ctx context.Context, inputs []*OpsInsertSystemLogInput) (int64, error)
	ListSystemLogsFn                 func(ctx context.Context, filter *OpsSystemLogFilter) (*OpsSystemLogList, error)
	GetDashboardOverviewFn           func(ctx context.Context, filter *OpsDashboardFilter) (*OpsDashboardOverview, error)
	GetIncidentImpactFn              func(ctx context.Context, filter *OpsDashboardFilter) (*OpsIncidentImpact, error)
	ListAlertEventsFn                func(ctx context.Context, filter *OpsAlertEventFilter) ([]*OpsAlertEvent, error)
	ListAlertRulesFn                 func(ctx context.Context) ([]*OpsAlertRule, error)
	CreateAlertRuleFn                func(ctx context.Context, input *OpsAlertRule) (*OpsAlertRule, error)
	UpdateAlertRuleFn                func(ctx context.Context, input *OpsAlertRule) (*OpsAlertRule, error)
	GetActiveAlertEventFn            func(ctx context.Context, ruleID int64) (*OpsAlertEvent, error)
	GetLatestAlertEventFn            func(ctx context.Context, ruleID int64) (*OpsAlertEvent, error)
	GetMergeableAlertEventFn         func(ctx context.Context, eventKey string, since time.Time) (*OpsAlertEvent, error)
	GetCompoundAlertStatsFn          func(ctx context.Context, filter *OpsCompoundAlertStatsFilter) (*OpsCompoundAlertStats, error)
	CreateAlertEventFn               func(ctx context.Context, event *OpsAlertEvent) (*OpsAlertEvent, error)
	MergeAlertEventFn                func(ctx context.Context, eventID int64, event *OpsAlertEvent) (*OpsAlertEvent, error)
	UpdateAlertEventStatusFn         func(ctx context.Context, eventID int64, status string, note string, processingAction string, operatorID *int64, resolvedAt *time.Time) error
	UpdateAlertEventAITaskIDFn       func(ctx context.Context, eventID int64, taskID int64) error
	DeleteSystemLogsFn               func(ctx context.Context, filter *OpsSystemLogCleanupFilter) (int64, error)
	InsertSystemLogCleanupAuditFn    func(ctx context.Context, input *OpsSystemLogCleanupAudit) error
}

func (m *opsRepoMock) InsertErrorLog(ctx context.Context, input *OpsInsertErrorLogInput) (int64, error) {
	if m.InsertErrorLogFn != nil {
		return m.InsertErrorLogFn(ctx, input)
	}
	return 0, nil
}

func (m *opsRepoMock) BatchInsertErrorLogs(ctx context.Context, inputs []*OpsInsertErrorLogInput) (int64, error) {
	if m.BatchInsertErrorLogsFn != nil {
		return m.BatchInsertErrorLogsFn(ctx, inputs)
	}
	return int64(len(inputs)), nil
}

func (m *opsRepoMock) ListErrorLogs(ctx context.Context, filter *OpsErrorLogFilter) (*OpsErrorLogList, error) {
	return &OpsErrorLogList{Errors: []*OpsErrorLog{}, Page: 1, PageSize: 20}, nil
}

func (m *opsRepoMock) ListUnifiedErrors(ctx context.Context, filter *OpsUnifiedErrorListFilter) (*OpsUnifiedErrorList, error) {
	if m.ListUnifiedErrorsFn != nil {
		return m.ListUnifiedErrorsFn(ctx, filter)
	}
	return &OpsUnifiedErrorList{Items: []*OpsUnifiedErrorItem{}, Page: 1, PageSize: 20}, nil
}

func (m *opsRepoMock) ListUnifiedErrorsForAIAnalysis(ctx context.Context, filter *OpsUnifiedErrorListFilter, maxSamples int) (*OpsUnifiedErrorList, error) {
	if m.ListUnifiedErrorsForAIAnalysisFn != nil {
		return m.ListUnifiedErrorsForAIAnalysisFn(ctx, filter, maxSamples)
	}
	return m.ListUnifiedErrors(ctx, filter)
}

func (m *opsRepoMock) CreateAIAnalysisTaskIfAllowed(ctx context.Context, input *OpsAIAnalysisTaskCreateInput, maxActive int) (*OpsAIAnalysisTask, OpsAIAnalysisTaskCreateResult, error) {
	if m.CreateAIAnalysisTaskIfAllowedFn != nil {
		return m.CreateAIAnalysisTaskIfAllowedFn(ctx, input, maxActive)
	}
	return &OpsAIAnalysisTask{ID: 1, SourceType: input.SourceType, SourceID: input.SourceID, TriggerType: input.TriggerType, TriggerUserID: input.TriggerUserID, TimeStart: input.TimeStart, TimeEnd: input.TimeEnd, FiltersJSON: input.FiltersJSON, Status: input.Status, SampleCount: input.SampleCount, Provider: input.Provider, Model: input.Model, CreatedAt: time.Now(), UpdatedAt: time.Now()}, OpsAIAnalysisTaskCreateResultCreated, nil
}

func (m *opsRepoMock) ClaimNextAIAnalysisTask(ctx context.Context) (*OpsAIAnalysisTask, error) {
	if m.ClaimNextAIAnalysisTaskFn != nil {
		return m.ClaimNextAIAnalysisTaskFn(ctx)
	}
	return nil, nil
}

func (m *opsRepoMock) UpdateAIAnalysisTask(ctx context.Context, taskID int64, update *OpsAIAnalysisTaskUpdate) (*OpsAIAnalysisTask, error) {
	if m.UpdateAIAnalysisTaskFn != nil {
		return m.UpdateAIAnalysisTaskFn(ctx, taskID, update)
	}
	return &OpsAIAnalysisTask{ID: taskID, Status: update.Status, CreatedAt: time.Now(), UpdatedAt: time.Now()}, nil
}

func (m *opsRepoMock) GetAIAnalysisTask(ctx context.Context, taskID int64) (*OpsAIAnalysisTask, error) {
	if m.GetAIAnalysisTaskFn != nil {
		return m.GetAIAnalysisTaskFn(ctx, taskID)
	}
	return &OpsAIAnalysisTask{ID: taskID, Status: OpsAIAnalysisStatusPending, CreatedAt: time.Now(), UpdatedAt: time.Now()}, nil
}

func (m *opsRepoMock) GetAIAnalysisReport(ctx context.Context, taskID int64) (*OpsAIAnalysisReport, error) {
	if m.GetAIAnalysisReportFn != nil {
		return m.GetAIAnalysisReportFn(ctx, taskID)
	}
	return nil, sql.ErrNoRows
}

func (m *opsRepoMock) InsertAIAnalysisReport(ctx context.Context, report *OpsAIAnalysisReport) error {
	return nil
}

func (m *opsRepoMock) UpdateAIAnalysisReportFeedback(ctx context.Context, input *OpsAIAnalysisFeedbackInput) (*OpsAIAnalysisReport, error) {
	if m.UpdateAIAnalysisReportFeedbackFn != nil {
		return m.UpdateAIAnalysisReportFeedbackFn(ctx, input)
	}
	now := time.Now()
	return &OpsAIAnalysisReport{TaskID: input.TaskID, FeedbackStatus: input.FeedbackStatus, FeedbackNote: input.FeedbackNote, FeedbackUserID: &input.FeedbackUserID, FeedbackAt: &now, CreatedAt: now, UpdatedAt: now}, nil
}

func (m *opsRepoMock) GetLatestAutoAIAnalysisTask(ctx context.Context) (*OpsAIAnalysisTask, error) {
	if m.GetLatestAutoAIAnalysisTaskFn != nil {
		return m.GetLatestAutoAIAnalysisTaskFn(ctx)
	}
	return nil, nil
}

func (m *opsRepoMock) ListAIAnalysisTasks(ctx context.Context, limit int) ([]*OpsAIAnalysisTask, error) {
	if m.ListAIAnalysisTasksFn != nil {
		return m.ListAIAnalysisTasksFn(ctx, limit)
	}
	return []*OpsAIAnalysisTask{}, nil
}

func (m *opsRepoMock) ListAIAnalysisReportHistory(ctx context.Context, limit int) ([]*OpsAIAnalysisReportHistoryItem, error) {
	if m.ListAIAnalysisReportHistoryFn != nil {
		return m.ListAIAnalysisReportHistoryFn(ctx, limit)
	}
	return []*OpsAIAnalysisReportHistoryItem{}, nil
}

func (m *opsRepoMock) GetErrorLogByID(ctx context.Context, id int64) (*OpsErrorLogDetail, error) {
	if m.GetErrorLogByIDFn != nil {
		return m.GetErrorLogByIDFn(ctx, id)
	}
	return &OpsErrorLogDetail{}, nil
}

func (m *opsRepoMock) GetUserErrorLogByID(ctx context.Context, userID, id int64) (*OpsErrorLogDetail, error) {
	if m.GetUserErrorLogByIDFn != nil {
		return m.GetUserErrorLogByIDFn(ctx, userID, id)
	}
	return m.GetErrorLogByID(ctx, id)
}

func (m *opsRepoMock) ListRequestDetails(ctx context.Context, filter *OpsRequestDetailFilter) ([]*OpsRequestDetail, int64, error) {
	return []*OpsRequestDetail{}, 0, nil
}

func (m *opsRepoMock) BatchInsertSystemLogs(ctx context.Context, inputs []*OpsInsertSystemLogInput) (int64, error) {
	if m.BatchInsertSystemLogsFn != nil {
		return m.BatchInsertSystemLogsFn(ctx, inputs)
	}
	return int64(len(inputs)), nil
}

func (m *opsRepoMock) ListSystemLogs(ctx context.Context, filter *OpsSystemLogFilter) (*OpsSystemLogList, error) {
	if m.ListSystemLogsFn != nil {
		return m.ListSystemLogsFn(ctx, filter)
	}
	return &OpsSystemLogList{Logs: []*OpsSystemLog{}, Total: 0, Page: 1, PageSize: 50}, nil
}

func (m *opsRepoMock) DeleteSystemLogs(ctx context.Context, filter *OpsSystemLogCleanupFilter) (int64, error) {
	if m.DeleteSystemLogsFn != nil {
		return m.DeleteSystemLogsFn(ctx, filter)
	}
	return 0, nil
}

func (m *opsRepoMock) InsertSystemLogCleanupAudit(ctx context.Context, input *OpsSystemLogCleanupAudit) error {
	if m.InsertSystemLogCleanupAuditFn != nil {
		return m.InsertSystemLogCleanupAuditFn(ctx, input)
	}
	return nil
}

func (m *opsRepoMock) UpdateErrorResolution(ctx context.Context, errorID int64, resolved bool, resolvedByUserID *int64, resolvedAt *time.Time) error {
	return nil
}

func (m *opsRepoMock) GetWindowStats(ctx context.Context, filter *OpsDashboardFilter) (*OpsWindowStats, error) {
	return &OpsWindowStats{}, nil
}

func (m *opsRepoMock) GetRealtimeTrafficSummary(ctx context.Context, filter *OpsDashboardFilter) (*OpsRealtimeTrafficSummary, error) {
	return &OpsRealtimeTrafficSummary{}, nil
}

func (m *opsRepoMock) GetDashboardOverview(ctx context.Context, filter *OpsDashboardFilter) (*OpsDashboardOverview, error) {
	if m.GetDashboardOverviewFn != nil {
		return m.GetDashboardOverviewFn(ctx, filter)
	}
	return &OpsDashboardOverview{}, nil
}

func (m *opsRepoMock) GetIncidentImpact(ctx context.Context, filter *OpsDashboardFilter) (*OpsIncidentImpact, error) {
	if m.GetIncidentImpactFn != nil {
		return m.GetIncidentImpactFn(ctx, filter)
	}
	return &OpsIncidentImpact{}, nil
}

func (m *opsRepoMock) GetThroughputTrend(ctx context.Context, filter *OpsDashboardFilter, bucketSeconds int) (*OpsThroughputTrendResponse, error) {
	return &OpsThroughputTrendResponse{}, nil
}

func (m *opsRepoMock) GetLatencyHistogram(ctx context.Context, filter *OpsDashboardFilter) (*OpsLatencyHistogramResponse, error) {
	return &OpsLatencyHistogramResponse{}, nil
}

func (m *opsRepoMock) GetErrorTrend(ctx context.Context, filter *OpsDashboardFilter, bucketSeconds int) (*OpsErrorTrendResponse, error) {
	return &OpsErrorTrendResponse{}, nil
}

func (m *opsRepoMock) GetErrorDistribution(ctx context.Context, filter *OpsDashboardFilter) (*OpsErrorDistributionResponse, error) {
	return &OpsErrorDistributionResponse{}, nil
}

func (m *opsRepoMock) GetOpenAITokenStats(ctx context.Context, filter *OpsOpenAITokenStatsFilter) (*OpsOpenAITokenStatsResponse, error) {
	return &OpsOpenAITokenStatsResponse{}, nil
}

func (m *opsRepoMock) InsertSystemMetrics(ctx context.Context, input *OpsInsertSystemMetricsInput) error {
	return nil
}

func (m *opsRepoMock) GetLatestSystemMetrics(ctx context.Context, windowMinutes int) (*OpsSystemMetricsSnapshot, error) {
	return &OpsSystemMetricsSnapshot{}, nil
}

func (m *opsRepoMock) UpsertJobHeartbeat(ctx context.Context, input *OpsUpsertJobHeartbeatInput) error {
	return nil
}

func (m *opsRepoMock) ListJobHeartbeats(ctx context.Context) ([]*OpsJobHeartbeat, error) {
	return []*OpsJobHeartbeat{}, nil
}

func (m *opsRepoMock) ListAlertRules(ctx context.Context) ([]*OpsAlertRule, error) {
	if m.ListAlertRulesFn != nil {
		return m.ListAlertRulesFn(ctx)
	}
	return []*OpsAlertRule{}, nil
}

func (m *opsRepoMock) CreateAlertRule(ctx context.Context, input *OpsAlertRule) (*OpsAlertRule, error) {
	if m.CreateAlertRuleFn != nil {
		return m.CreateAlertRuleFn(ctx, input)
	}
	return input, nil
}

func (m *opsRepoMock) UpdateAlertRule(ctx context.Context, input *OpsAlertRule) (*OpsAlertRule, error) {
	if m.UpdateAlertRuleFn != nil {
		return m.UpdateAlertRuleFn(ctx, input)
	}
	return input, nil
}

func (m *opsRepoMock) DeleteAlertRule(ctx context.Context, id int64) error {
	return nil
}

func (m *opsRepoMock) ListAlertEvents(ctx context.Context, filter *OpsAlertEventFilter) ([]*OpsAlertEvent, error) {
	if m.ListAlertEventsFn != nil {
		return m.ListAlertEventsFn(ctx, filter)
	}
	return []*OpsAlertEvent{}, nil
}

func (m *opsRepoMock) GetAlertEventByID(ctx context.Context, eventID int64) (*OpsAlertEvent, error) {
	return &OpsAlertEvent{}, nil
}

func (m *opsRepoMock) GetActiveAlertEvent(ctx context.Context, ruleID int64) (*OpsAlertEvent, error) {
	if m.GetActiveAlertEventFn != nil {
		return m.GetActiveAlertEventFn(ctx, ruleID)
	}
	return nil, nil
}

func (m *opsRepoMock) GetLatestAlertEvent(ctx context.Context, ruleID int64) (*OpsAlertEvent, error) {
	if m.GetLatestAlertEventFn != nil {
		return m.GetLatestAlertEventFn(ctx, ruleID)
	}
	return nil, nil
}

func (m *opsRepoMock) GetMergeableAlertEvent(ctx context.Context, eventKey string, since time.Time) (*OpsAlertEvent, error) {
	if m.GetMergeableAlertEventFn != nil {
		return m.GetMergeableAlertEventFn(ctx, eventKey, since)
	}
	return nil, nil
}

func (m *opsRepoMock) GetCompoundAlertStats(ctx context.Context, filter *OpsCompoundAlertStatsFilter) (*OpsCompoundAlertStats, error) {
	if m.GetCompoundAlertStatsFn != nil {
		return m.GetCompoundAlertStatsFn(ctx, filter)
	}
	return &OpsCompoundAlertStats{}, nil
}

func (m *opsRepoMock) CreateAlertEvent(ctx context.Context, event *OpsAlertEvent) (*OpsAlertEvent, error) {
	if m.CreateAlertEventFn != nil {
		return m.CreateAlertEventFn(ctx, event)
	}
	return event, nil
}

func (m *opsRepoMock) MergeAlertEvent(ctx context.Context, eventID int64, event *OpsAlertEvent) (*OpsAlertEvent, error) {
	if m.MergeAlertEventFn != nil {
		return m.MergeAlertEventFn(ctx, eventID, event)
	}
	event.ID = eventID
	event.MergedCount++
	return event, nil
}

func (m *opsRepoMock) UpdateAlertEventStatus(ctx context.Context, eventID int64, status string, note string, processingAction string, operatorID *int64, resolvedAt *time.Time) error {
	if m.UpdateAlertEventStatusFn != nil {
		return m.UpdateAlertEventStatusFn(ctx, eventID, status, note, processingAction, operatorID, resolvedAt)
	}
	return nil
}

func (m *opsRepoMock) UpdateAlertEventEmailSent(ctx context.Context, eventID int64, emailSent bool) error {
	return nil
}

func (m *opsRepoMock) UpdateAlertEventAITaskID(ctx context.Context, eventID int64, taskID int64) error {
	if m.UpdateAlertEventAITaskIDFn != nil {
		return m.UpdateAlertEventAITaskIDFn(ctx, eventID, taskID)
	}
	return nil
}

func (m *opsRepoMock) CreateAlertSilence(ctx context.Context, input *OpsAlertSilence) (*OpsAlertSilence, error) {
	return input, nil
}

func (m *opsRepoMock) IsAlertSilenced(ctx context.Context, ruleID int64, platform string, groupID *int64, region *string, now time.Time) (bool, error) {
	return false, nil
}

func (m *opsRepoMock) UpsertHourlyMetrics(ctx context.Context, startTime, endTime time.Time) error {
	return nil
}

func (m *opsRepoMock) UpsertDailyMetrics(ctx context.Context, startTime, endTime time.Time) error {
	return nil
}

func (m *opsRepoMock) GetLatestHourlyBucketStart(ctx context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (m *opsRepoMock) GetLatestDailyBucketDate(ctx context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (m *opsRepoMock) ListCacheStatsRows(ctx context.Context, filter *CacheStatsFilter) ([]*CacheStatsRawRow, error) {
	return nil, nil
}

func (m *opsRepoMock) ListPromptCacheStats(ctx context.Context, filter *CacheStatsFilter) (*PromptCacheStatsRaw, error) {
	return &PromptCacheStatsRaw{}, nil
}

var _ OpsRepository = (*opsRepoMock)(nil)
