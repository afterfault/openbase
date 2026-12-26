// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"strconv"
)

// framesRead is how many iframes of a page are read; pages with ads have
// dozens.
const framesRead = 10

// pageTree is the tab's accessibility tree with the content of its iframes
// in place, so that snapshots, outlines, find and change reports all see
// it. An iframe that cannot be read is marked sealed.
func (b *Browser) pageTree(ctx context.Context, t *Tab) (*axTree, error) {
	tree, err := b.axTree(ctx, t, "")
	if err != nil {
		return nil, err
	}
	read := 0
	b.graftFrames(ctx, t, tree, tree, &read)
	return tree, nil
}

// graftFrames puts the trees of from's iframes into page. from is page
// itself or a frame's tree already in it.
func (b *Browser) graftFrames(ctx context.Context, t *Tab, page, from *axTree, read *int) {
	for _, n := range from.order {
		if n.Ignored || n.Backend == 0 || n.Role.str() != "Iframe" {
			continue
		}
		if *read >= framesRead || ctx.Err() != nil {
			return
		}
		*read++
		var d struct {
			Node struct {
				FrameID string `json:"frameId"`
			} `json:"node"`
		}
		if err := b.call(ctx, t, "DOM.describeNode", map[string]any{"backendNodeId": n.Backend}, &d); err != nil || d.Node.FrameID == "" {
			continue
		}
		sub, err := b.subTree(ctx, t, from, d.Node.FrameID)
		if err != nil {
			n.sealed = true
			continue
		}
		// Each frame numbers its nodes itself.
		prefix := strconv.Itoa(*read) + ":"
		for _, c := range sub.order {
			c.NodeID = prefix + c.NodeID
			for i := range c.ChildIDs {
				c.ChildIDs[i] = prefix + c.ChildIDs[i]
			}
			page.nodes[c.NodeID] = c
		}
		n.ChildIDs = sub.root.ChildIDs
		b.graftFrames(ctx, t, page, sub, read)
		if sub.seq == page.seq {
			page.order = append(page.order, sub.order...)
		} else {
			// Refs of an out-of-process frame are looked up again in that
			// frame's own tree, so they are counted in it too.
			b.remember(t, treeRefs(sub))
		}
	}
}
