package cli

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"

	"wherare/internal/protocol"
)

type boardOutput struct {
	Counts      map[string]int      `json:"counts"`
	ActiveItems []protocol.WorkItem `json:"active_items"`
}

func (c *CLI) newBoardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "board",
		Short: "以文本方式汇总工作项状态",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			items, err := fetchAllItems(cmd.Context(), env)
			if err != nil {
				return err
			}
			counts := map[string]int{
				protocol.KindDirection + "/" + protocol.StatusDirectionActive: 0,
				protocol.KindDirection + "/" + protocol.StatusDirectionPaused: 0,
				protocol.KindDirection + "/" + protocol.StatusDirectionDone:   0,
				protocol.KindBug + "/" + protocol.StatusBugOpen:               0,
				protocol.KindBug + "/" + protocol.StatusBugInProgress:         0,
				protocol.KindBug + "/" + protocol.StatusBugFixed:              0,
				protocol.KindBug + "/" + protocol.StatusBugWontFix:            0,
				protocol.KindMemo + "/" + protocol.StatusMemoActive:           0,
				protocol.KindMemo + "/" + protocol.StatusMemoArchived:         0,
			}
			active := make([]protocol.WorkItem, 0)
			for _, item := range items {
				counts[item.Kind+"/"+item.Status]++
				if isActiveStatus(item.Kind, item.Status) {
					active = append(active, item)
				}
			}
			if c.jsonOut {
				return c.printJSON(boardOutput{Counts: counts, ActiveItems: active})
			}
			for _, kind := range []string{protocol.KindDirection, protocol.KindBug, protocol.KindMemo} {
				fmt.Fprintf(c.out, "%s: ", kindLabel(kind))
				switch kind {
				case protocol.KindDirection:
					fmt.Fprintf(c.out, "进行中 %d，暂停 %d，已完成 %d\n",
						counts[kind+"/"+protocol.StatusDirectionActive],
						counts[kind+"/"+protocol.StatusDirectionPaused],
						counts[kind+"/"+protocol.StatusDirectionDone])
				case protocol.KindBug:
					fmt.Fprintf(c.out, "待处理 %d，处理中 %d，已修复 %d，不修复 %d\n",
						counts[kind+"/"+protocol.StatusBugOpen],
						counts[kind+"/"+protocol.StatusBugInProgress],
						counts[kind+"/"+protocol.StatusBugFixed],
						counts[kind+"/"+protocol.StatusBugWontFix])
				case protocol.KindMemo:
					fmt.Fprintf(c.out, "有效 %d，已归档 %d\n",
						counts[kind+"/"+protocol.StatusMemoActive],
						counts[kind+"/"+protocol.StatusMemoArchived])
				}
			}
			if len(active) > 0 {
				fmt.Fprintln(c.out)
				rows := make([][]string, 0, len(active))
				for i := 0; i < len(active) && len(rows) < 30; i++ {
					item := active[i]
					rows = append(rows, []string{
						strconv.FormatInt(item.ID, 10), kindLabel(item.Kind), item.Title,
						statusLabel(item.Kind, item.Status), priorityLabel(item.Priority),
						emptyDash(item.Assignee),
					})
				}
				c.printTable([]string{"ID", "类型", "标题", "状态", "优先级", "负责人"}, rows)
			}
			return nil
		},
	}
}

func fetchAllItems(ctx context.Context, env *clientEnv) ([]protocol.WorkItem, error) {
	all := make([]protocol.WorkItem, 0)
	cursor := ""
	for {
		q := url.Values{}
		q.Set("limit", "500")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		resp, err := env.client.Items(ctx, q)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Items...)
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	return all, nil
}

func isActiveStatus(kind, status string) bool {
	switch kind {
	case protocol.KindDirection:
		return status == protocol.StatusDirectionActive || status == protocol.StatusDirectionPaused
	case protocol.KindBug:
		return status == protocol.StatusBugOpen || status == protocol.StatusBugInProgress
	case protocol.KindMemo:
		return status == protocol.StatusMemoActive
	default:
		return false
	}
}
