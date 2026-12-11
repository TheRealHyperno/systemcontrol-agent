package main

import (
	"fmt"
	"image/color"
	"strings"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

// Colors used across the panel (kept as a tiny palette mirroring the web one).
var (
	colCard     = color.NRGBA{R: 0x15, G: 0x1a, B: 0x21, A: 0xff}
	colCardLine = color.NRGBA{R: 0x23, G: 0x2b, B: 0x36, A: 0xff}
	colDim      = color.NRGBA{R: 0x8a, G: 0x94, B: 0xa3, A: 0xff}
	colOk       = color.NRGBA{R: 0x4a, G: 0xde, B: 0x80, A: 0xff}
	colWarn     = color.NRGBA{R: 0xfb, G: 0xbf, B: 0x24, A: 0xff}
	colDanger   = color.NRGBA{R: 0xf8, G: 0x71, B: 0x71, A: 0xff}
	colHover    = color.NRGBA{R: 0x1c, G: 0x23, B: 0x2d, A: 0xff}
)

// layoutRoot renders the whole window: background fill, header with tabs,
// then the active tab.
func (ui *appUI) layoutRoot(gtx layout.Context) layout.Dimensions {
	// Paint the window background first — gio clears to white otherwise.
	defer clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, color.NRGBA{R: 0x0e, G: 0x11, B: 0x16, A: 0xff})

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return ui.layoutHeader(gtx)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			switch ui.tab {
			case tabDashboard:
				return ui.layoutDashboard(gtx)
			case tabApprovals:
				return ui.layoutApprovals(gtx)
			case tabSessions:
				return ui.layoutSessions(gtx)
			case tabLog:
				return ui.layoutLog(gtx)
			}
			return layout.Dimensions{}
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return ui.layoutStatusBar(gtx)
		}),
	)
}

// layoutHeader is the top bar: title + status dot + tab buttons.
func (ui *appUI) layoutHeader(gtx layout.Context) layout.Dimensions {
	st, _, _, _, _, _ := ui.state.snapshot()
	dotColor := colWarn
	label := "connecting…"
	switch {
	case st.Up:
		dotColor = colOk
		label = "daemon live"
	case ui.isBusy("start"):
		dotColor = colWarn
		label = "starting daemon…"
	default:
		dotColor = colDanger
		label = "daemon down"
	}

	return layout.Inset{Top: 10, Bottom: 10, Left: 16, Right: 16}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				title := material.H6(&ui.th, "SystemC")
				title.Color = ui.th.Palette.Fg
				return title.Layout(gtx)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Left: 10, Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return drawDot(gtx, dotColor)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							caption := material.Caption(&ui.th, label)
							caption.Color = colDim
							return layout.Inset{Left: 6}.Layout(gtx, caption.Layout)
						}),
					)
				})
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				tabs := []string{"Dashboard", "Approvals", "Sessions", "Log"}
				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx, tabsToChildren(gtx, ui, tabs)...)
			}),
		)
	})
}

func tabsToChildren(gtx layout.Context, ui *appUI, tabs []string) []layout.FlexChild {
	children := make([]layout.FlexChild, 0, len(tabs))
	for i, name := range tabs {
		i, name := i, name
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			active := ui.tab == tabKind(i)
			btn := material.Button(&ui.th, &ui.tabBtns[i], name)
			if active {
				btn.Background = ui.th.Palette.ContrastBg
				btn.Color = ui.th.Palette.ContrastFg
			} else {
				btn.Background = colCard
				btn.Color = colDim
			}
			btn.CornerRadius = 8
			return layout.Inset{Right: 6}.Layout(gtx, btn.Layout)
		}))
	}
	return children
}

// layoutDashboard shows status rows + daemon controls.
func (ui *appUI) layoutDashboard(gtx layout.Context) layout.Dimensions {
	st, _, _, _, _, clientErr := ui.state.snapshot()
	if !st.Up && clientErr != "" {
		return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					warn := material.Body1(&ui.th, "⚠ "+clientErr)
					warn.Color = colWarn
					return warn.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Top: 12}.Layout(gtx, material.Button(&ui.th, &ui.dashBtns.start, "Start daemon").Layout)
				}),
			)
		})
	}

	uptime := fmt.Sprintf("%.1fh", st.UptimeSeconds/3600)
	if st.UptimeSeconds < 86400 && st.UptimeSeconds >= 3600 {
		uptime = fmt.Sprintf("%.1fh", st.UptimeSeconds/3600)
	} else if st.UptimeSeconds < 3600 {
		uptime = fmt.Sprintf("%.0fm", st.UptimeSeconds/60)
	} else {
		uptime = fmt.Sprintf("%.1fd", st.UptimeSeconds/86400)
	}

	rateColor := colDim
	if st.RateCooling {
		rateColor = colWarn
	}

	return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		rows := []kvRow{
			{"Version", st.Version, ui.th.Palette.Fg},
			{"Model", st.Model + " on " + st.Source + " (" + st.Provider + ")", ui.th.Palette.Fg},
			{"Uptime", uptime, ui.th.Palette.Fg},
			{"Sessions", fmt.Sprint(st.Sessions), ui.th.Palette.Fg},
			{"Tools", fmt.Sprint(st.Tools), ui.th.Palette.Fg},
			{"Pending approvals", fmt.Sprint(st.Pending), pendingColor(st.Pending)},
			{"Rate limit", st.RateText, rateColor},
			{"Workspace", st.Workdir, colDim},
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return drawCard(gtx, ui.th, rows)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							refresh := material.Button(&ui.th, &ui.dashBtns.refresh, "Refresh")
							refresh.Background = colCard
							refresh.Color = ui.th.Palette.Fg
							refresh.CornerRadius = 8
							return layout.Inset{Right: 10}.Layout(gtx, refresh.Layout)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							if st.Up {
								stop := material.Button(&ui.th, &ui.dashBtns.stop, "Stop daemon")
								stop.Background = color.NRGBA{R: 0x2a, G: 0x14, B: 0x14, A: 0xff}
								stop.Color = colDanger
								stop.CornerRadius = 8
								return layout.Inset{Right: 10}.Layout(gtx, stop.Layout)
							}
							start := material.Button(&ui.th, &ui.dashBtns.start, "Start daemon")
							start.Background = ui.th.Palette.ContrastBg
							start.Color = ui.th.Palette.ContrastFg
							start.CornerRadius = 8
							return start.Layout(gtx)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							open := material.Button(&ui.th, &ui.dashBtns.openPanel, "Full panel (web)")
							open.Background = colCard
							open.Color = ui.th.Palette.Fg
							open.CornerRadius = 8
							return open.Layout(gtx)
						}),
					)
				})
			}),
		)
	})
}

type kvRow struct {
	key   string
	value string
	color color.NRGBA
}

func pendingColor(pending int) color.NRGBA {
	if pending > 0 {
		return colWarn
	}
	return colDim
}

// drawCard renders a rounded card of key/value rows.
func drawCard(gtx layout.Context, th material.Theme, rows []kvRow) layout.Dimensions {
	return cardBackground(gtx, colCard, func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: 14, Bottom: 14, Left: 18, Right: 18}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			children := make([]layout.FlexChild, 0, len(rows))
			for _, row := range rows {
				row := row
				children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							k := material.Body2(&th, row.key)
							k.Color = colDim
							return layout.Inset{Right: 16, Top: 2, Bottom: 2}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
								gtx.Constraints.Max.X = gtx.Dp(190)
								return k.Layout(gtx)
							})
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							v := material.Body2(&th, row.value)
							v.Color = row.color
							return v.Layout(gtx)
						}),
					)
				}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
		})
	})
}

// cardBackground paints a rounded rect behind content.
func cardBackground(gtx layout.Context, bg color.NRGBA, content layout.Widget) layout.Dimensions {
	macro := op.Record(gtx.Ops)
	dims := content(gtx)
	call := macro.Stop()
	defer clip.UniformRRect(imageRect(0, 0, dims.Size.X, dims.Size.Y), 10).Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, bg)
	call.Add(gtx.Ops)
	return dims
}

// layoutApprovals lists pending requests with Approve/Deny per row.
func (ui *appUI) layoutApprovals(gtx layout.Context) layout.Dimensions {
	_, approvals, _, _, _, _ := ui.state.snapshot()
	if len(approvals) == 0 {
		return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			empty := material.Body1(&ui.th, "Nothing waiting. 🎉")
			empty.Color = colDim
			return empty.Layout(gtx)
		})
	}
	return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return ui.list.Layout(gtx, len(approvals), func(gtx layout.Context, i int) layout.Dimensions {
			a := approvals[i]
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return cardBackground(gtx, colCard, func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Top: 12, Bottom: 12, Left: 14, Right: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										risk := material.Caption(&ui.th, strings.ToUpper(a.Risk))
										risk.Color = riskColor(a.Risk)
										return layout.Inset{Right: 10}.Layout(gtx, risk.Layout)
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										tool := material.Body2(&ui.th, a.Tool)
										tool.Color = ui.th.Palette.Fg
										return tool.Layout(gtx)
									}),
								)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								summary := material.Body2(&ui.th, truncate(a.Summary, 200))
								summary.Color = colDim
								summary.Font.Typeface = "monospace"
								return layout.Inset{Top: 6, Bottom: 10}.Layout(gtx, summary.Layout)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								approveBtn := material.Button(&ui.th, &ui.approve[i], "✓ Approve")
								approveBtn.Background = colOk
								approveBtn.Color = color.NRGBA{R: 0x06, G: 0x1f, B: 0x12, A: 0xff}
								approveBtn.CornerRadius = 8
								denyBtn := material.Button(&ui.th, &ui.deny[i], "✕ Deny")
								denyBtn.Background = color.NRGBA{}
								denyBtn.Color = colDanger
								denyBtn.CornerRadius = 8
								return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										return layout.Inset{Right: 10}.Layout(gtx, approveBtn.Layout)
									}),
									layout.Rigid(denyBtn.Layout),
								)
							}),
						)
					})
				})
			})
		})
	})
}

// layoutSessions lists conversation sessions with Reset per row.
func (ui *appUI) layoutSessions(gtx layout.Context) layout.Dimensions {
	_, _, sessions, _, _, _ := ui.state.snapshot()
	if len(sessions) == 0 {
		return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			empty := material.Body1(&ui.th, "No sessions yet.")
			empty.Color = colDim
			return empty.Layout(gtx)
		})
	}
	return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return ui.list.Layout(gtx, len(sessions), func(gtx layout.Context, i int) layout.Dimensions {
			s := sessions[i]
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return cardBackground(gtx, colCard, func(gtx layout.Context) layout.Dimensions {
					return layout.Inset{Top: 10, Bottom: 10, Left: 14, Right: 14}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										key := material.Body2(&ui.th, s.Key)
										key.Color = ui.th.Palette.Fg
										key.Font.Typeface = "monospace"
										return key.Layout(gtx)
									}),
									layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
										return layout.Dimensions{}
									}),
									layout.Rigid(func(gtx layout.Context) layout.Dimensions {
										resetBtn := material.Button(&ui.th, &ui.reset[i], "Reset")
										resetBtn.Background = color.NRGBA{R: 0x2a, G: 0x14, B: 0x14, A: 0xff}
										resetBtn.Color = colDanger
										resetBtn.CornerRadius = 8
										return resetBtn.Layout(gtx)
									}),
								)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								info := material.Caption(&ui.th, fmt.Sprintf("%s · %d turns · %s · %s", s.Label, s.Turns, s.When, s.Preview))
								info.Color = colDim
								return layout.Inset{Top: 4}.Layout(gtx, info.Layout)
							}),
						)
					})
				})
			})
		})
	})
}

// layoutLog shows the recent activity feed.
func (ui *appUI) layoutLog(gtx layout.Context) layout.Dimensions {
	_, _, _, logs, _, _ := ui.state.snapshot()
	if len(logs) == 0 {
		return layout.UniformInset(unit.Dp(16)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			empty := material.Body1(&ui.th, "No events yet.")
			empty.Color = colDim
			return empty.Layout(gtx)
		})
	}
	return layout.Inset{Left: 16, Right: 16, Top: 12, Bottom: 8}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return ui.logList.Layout(gtx, len(logs), func(gtx layout.Context, i int) layout.Dimensions {
			row := logs[i]
			return layout.Inset{Bottom: 3}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						t := material.Body2(&ui.th, row.Time)
						t.Color = colDim
						t.TextSize = unit.Sp(12)
						return layout.Inset{Right: 10}.Layout(gtx, t.Layout)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						ty := material.Body2(&ui.th, row.Type)
						ty.Color = eventColor(row.Type)
						ty.TextSize = unit.Sp(12)
						return layout.Inset{Right: 10}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							gtx.Constraints.Max.X = gtx.Dp(150)
							return ty.Layout(gtx)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						txt := material.Body2(&ui.th, truncate(row.Text, 160))
						txt.Color = ui.th.Palette.Fg
						txt.TextSize = unit.Sp(12)
						return txt.Layout(gtx)
					}),
				)
			})
		})
	})
}

// layoutStatusBar is the bottom line: base URL + hints.
func (ui *appUI) layoutStatusBar(gtx layout.Context) layout.Dimensions {
	_, _, _, _, _, clientErr := ui.state.snapshot()
	text := "daemon: " + ui.base
	if clientErr != "" {
		text += "  ·  " + clientErr
	}
	bar := material.Caption(&ui.th, text)
	bar.Color = colDim
	return layout.Inset{Top: 6, Bottom: 8, Left: 16, Right: 16}.Layout(gtx, bar.Layout)
}

func eventColor(typ string) color.NRGBA {
	switch {
	case strings.Contains(typ, "failed"), typ == "error":
		return colDanger
	case strings.Contains(typ, "approval"), typ == "rate_limited", typ == "key_notice":
		return colWarn
	default:
		return colDim
	}
}

func riskColor(risk string) color.NRGBA {
	switch risk {
	case "high":
		return colDanger
	case "medium":
		return colWarn
	default:
		return colOk
	}
}

// drawDot paints a small status circle.
func drawDot(gtx layout.Context, col color.NRGBA) layout.Dimensions {
	const size = 10
	defer clip.UniformRRect(imageRect(0, 0, size, size), size/2).Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, col)
	return layout.Dimensions{Size: imagePoint(size, size)}
}

// monospaceLabel returns a label forced onto a monospace face.
func monospaceLabel(th *material.Theme, txt string) material.LabelStyle {
	lbl := material.Body2(th, txt)
	lbl.Font.Typeface = "monospace"
	return lbl
}
