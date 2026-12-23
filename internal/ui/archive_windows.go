package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"sinsulhardworker/internal/remote/pbclient"
	syncengine "sinsulhardworker/internal/sync"
)

func archiveSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func (p *page) cloudArchive() func() {
	now := time.Now()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	dir := filepath.Join(p.DataDir, "downloads")
	var mode, prev, next, reload, list, folder, download *control
	var entries []syncengine.ArchiveEntry
	var loaded bool
	var server, owner string
	backups := func() bool { return mode.index() == 1 }
	reset := func() {
		loaded = false
		p.reshow()
		p.refresh()
	}
	move := func(offset int) {
		month = month.AddDate(0, offset, 0)
		reset()
	}
	p.with(anchorAuto, span{contentL, contentR}, func() {
		p.card(248, 116, 888, 534)
		mode = p.combo(268, 134, 130, []string{"일지", "DB 백업"}, 0)
		mode.change = reset
		p.when(func() bool { return !backups() }, func() {
			prev = p.iconButton(414, 134, 34, "\ue76b", func() { move(-1) })
			p.left(func() {
				p.dynamic(452, 134, 122, 34, fontSection, ink, co.DT_CENTER, func() string { return month.Format("2006년 1월") })
			})
			next = p.iconButton(578, 134, 34, "\ue76c", func() { move(1) })
		})
		p.right(func() {
			reload = p.button(1006, 134, 110, "새로고침", false, reset)
		})
		list = p.list(268, 184, 848, 390, []string{"보관 시각", "유형", "크기", "파일 이름"}, 166, 100, 105, 0)
		p.caption(268, 600, 420, 24, "다운로드 위치   ·   데이터 폴더 / downloads")
		p.right(func() {
			folder = p.button(878, 594, 110, "폴더 열기", false, func() { p.folder(dir) })
			download = p.button(998, 594, 118, "다운로드", true, func() {
				i := list.selectedRow()
				if p.keyMissing || p.linkBusy || p.Engine == nil || i < 0 || i >= len(entries) {
					return
				}
				entry := entries[i]
				p.perform("다운로드 중…", func(ctx context.Context) (string, error) {
					name, err := p.Engine.DownloadArchive(ctx, entry)
					return "저장 완료  ·  " + name, err
				}, nil, nil)
				p.refresh()
			})
		})
	})
	list.change = func() {
		i := list.selectedRow()
		download.EnableWindow(!p.linkBusy && i >= 0 && i < len(entries))
	}
	return func() {
		// A login can refresh hidden pages. Defer network access until this tab is visible.
		connected := !p.keyMissing && p.tab == linksTab && !p.Isolated && p.Engine != nil && p.Engine.LoggedIn()
		if connected {
			url, user, err := p.store.SyncAccount()
			connected = err == nil && user != ""
			if url != server || user != owner {
				loaded = false
				server, owner = url, user
			}
		}
		if !connected {
			loaded = false
		}
		if !loaded {
			entries = nil
			list.empty = "PocketBase에 로그인하면 일지와 백업이 표시됩니다."
			if connected {
				list.empty = "불러오는 중…"
			}
			list.rows(nil, -1)
		}
		if connected && !loaded && !p.linkBusy {
			loaded = true
			filter := month
			if backups() {
				filter = time.Time{}
			}
			var rows []syncengine.ArchiveEntry
			p.perform("", func(ctx context.Context) (string, error) {
				var err error
				rows, err = p.Engine.ListArchive(ctx, filter)
				return "", err
			}, func() {
				entries = rows
				labels := map[string]string{pbclient.S3CategoryJournal: "개인 일지", pbclient.S3CategoryReport: "회사 일지", "backup": "DB 백업"}
				var cells [][]string
				for _, v := range rows {
					cells = append(cells, []string{v.Updated().Local().Format("2006-01-02 15:04"), labels[v.Category()], archiveSize(v.Size()), v.Name()})
				}
				list.empty = "보관된 파일이 없습니다."
				list.rows(cells, 0)
			}, func(err error) { list.failed(err) })
		}
		for _, c := range []*control{mode, prev, next, reload} {
			c.EnableWindow(connected && !p.linkBusy)
		}
		info, err := os.Stat(dir)
		folder.EnableWindow(err == nil && info.IsDir())
		list.change()
	}
}
