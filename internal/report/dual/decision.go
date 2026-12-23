package dual

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"sinsulhardworker/internal/ai"
)

// Use the same privacy checks for yesterday's carry candidates and a
// generated report before including either in a provider request.
func safeCompanyFields(fields map[string]string, cfg ai.PrivacyConfig, previous ai.PrivacySplit) bool {
	if len(previous.DetectLeaks(fields)) != 0 {
		return false
	}
	for _, field := range fields {
		if ai.SanitizePreviousJournal(field, cfg) != strings.TrimSpace(strings.ReplaceAll(field, "\r\n", "\n")) {
			return false
		}
	}
	return true
}

// Keep the reviewed rows separate from the editable draft. Recheck runs on
// every edit and must neither call the service nor show stale findings.
type decisionSnapshot struct {
	report   ai.CompanyReport
	warnings []Warning
}

func (g *Generator) checkCompanyDecision(ctx context.Context, d *DualDraft, cfg ai.PrivacyConfig, previous ai.PrivacySplit) error {
	judge, ok := g.Extractor.Client.(*ai.Gemini)
	if !ok || strings.TrimPrefix(judge.Model, "models/") != ai.DefaultGeminiModel || d.CompanySource != "ai" || !d.hasPrivacy || len(d.Leaks) != 0 {
		return nil
	}
	if strings.TrimSpace(d.context.Notes) == "" && len(d.context.Items) == 0 {
		return nil
	}
	for _, count := range d.Counters {
		if count.Used > count.Capacity {
			return nil
		}
	}
	fields := d.Company.Fields()
	if len(fields) == 0 || !safeCompanyFields(fields, cfg, previous) {
		return nil
	}

	result, err := judge.ReviewCompany(ctx, d.context, d.Company)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var warnings []Warning
	if err != nil {
		// Don't expose provider errors or prevent saving a usable draft.
		warnings = append(warnings, Warning{"decision_unavailable", SeverityInfo, "", "AI 대조를 건너뛰었습니다."})
	} else {
		for _, i := range result.QuestionableToday {
			warnings = append(warnings, Warning{"decision_completion", SeverityWarn, fmt.Sprintf("today[%d].task", i), fmt.Sprintf("오늘 %d행의 완료 여부를 확인해 주세요.", i+1)})
		}
		if result.MissingFollowUp {
			warnings = append(warnings, Warning{"decision_missing", SeverityWarn, "", "메모에 적은 후속 업무가 빠졌는지 확인해 주세요."})
		}
	}
	if len(warnings) != 0 {
		d.decision = &decisionSnapshot{
			report: ai.CompanyReport{
				Today: slices.Clone(d.Company.Today), Tomorrow: slices.Clone(d.Company.Tomorrow),
				Issues: slices.Clone(d.Company.Issues), Misc: slices.Clone(d.Company.Misc),
			},
			warnings: warnings,
		}
		d.addDecisionWarnings()
	}
	return nil
}

func (d *DualDraft) addDecisionWarnings() {
	if d.decision == nil {
		return
	}
	r := d.decision.report
	if slices.Equal(r.Today, d.Company.Today) && slices.Equal(r.Tomorrow, d.Company.Tomorrow) &&
		slices.Equal(r.Issues, d.Company.Issues) && slices.Equal(r.Misc, d.Company.Misc) {
		d.Warnings = append(d.Warnings, d.decision.warnings...)
	}
}

// NeedsDecisionReview pauses one-click saving. Manual export remains possible.
func (d *DualDraft) NeedsDecisionReview() bool {
	for _, w := range d.Warnings {
		if w.Code == "decision_completion" || w.Code == "decision_missing" {
			return true
		}
	}
	return false
}
