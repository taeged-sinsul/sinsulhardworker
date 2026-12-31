package ui

import (
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/report/dual"
)

// splitReports moves reports saved by older versions to the separate journal
// and company folders. It runs before sync starts, which reads these paths.
func (a *app) splitReports() error {
	if a.DataDir == "" {
		return nil
	}
	rows, err := a.store.AllReportExports()
	if err != nil {
		return err
	}
	_, err = dual.SplitFolders(domain.PathsFor(a.DataDir).ReportsDir(), rows, func(list []domain.ReportExportRecord) error {
		for _, r := range list {
			if err := a.store.LinkReportFiles(r); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}
