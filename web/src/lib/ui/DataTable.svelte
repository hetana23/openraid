<script lang="ts" generics="T">
	// §3.4 Data table: 36px rows, tinted header, hover row, no stripes.
	// Numeric columns are right-aligned with tabular numbers.
	import type { Snippet } from 'svelte';
	import type { Column } from './types.ts';

	let {
		columns,
		rows,
		key,
		row,
		caption
	}: {
		columns: Column[];
		rows: T[];
		key: (item: T) => string;
		row: Snippet<[T]>; // renders the <td> cells for one item
		caption: string; // accessible name of the table
	} = $props();
</script>

<div class="wrap">
	<table>
		<caption class="visually-hidden">{caption}</caption>
		<thead>
			<tr>
				{#each columns as col (col.label)}
					<th scope="col" class:num={col.numeric}>
						<span class:visually-hidden={col.hideLabel}>{col.label}</span>
					</th>
				{/each}
			</tr>
		</thead>
		<tbody>
			{#each rows as item (key(item))}
				<tr>{@render row(item)}</tr>
			{/each}
		</tbody>
	</table>
</div>

<style>
	/* Tables may scroll horizontally inside themselves; the page never does (§2). */
	.wrap {
		position: relative; /* keeps hidden labels inside the scroll area */
		overflow-x: auto;
		/* overflow-x alone makes the browser add a vertical bar too */
		overflow-y: hidden;
		border: 1px solid var(--border);
		border-radius: var(--r-control);
	}

	table {
		width: 100%;
		border-collapse: collapse;
		font-size: var(--fs-body);
		/* Text wraps at spaces (Korean too); a word is split only when it
		   cannot fit a line on its own (break-word, not anywhere: that also
		   squeezes columns until names like "disk1" break mid-word).
		   Headers, numbers, badges and buttons keep one line. */
		word-break: keep-all;
		overflow-wrap: break-word;
	}

	th {
		height: var(--row-h);
		padding: 0 var(--sp-3);
		background: var(--surface-2);
		color: var(--text-muted);
		font-size: var(--fs-caption);
		font-weight: var(--fw-semibold);
		text-transform: uppercase;
		letter-spacing: 0.04em;
		text-align: left;
		white-space: nowrap;
	}

	th.num {
		text-align: right;
	}

	tbody tr {
		transition: background-color var(--duration) ease-out;
	}

	tbody tr:hover {
		background-color: var(--surface-2);
	}

	tbody :global(td) {
		height: var(--row-h);
		padding: var(--sp-1) var(--sp-3);
		border-top: 1px solid var(--border);
	}

	tbody :global(td.num),
	tbody :global(td.actions),
	tbody :global(td .badge),
	tbody :global(td button) {
		white-space: nowrap;
	}

	/* Button cells stay real table cells (a flex td drops out of the row and its
	   wrapped buttons get cut off); buttons sit on one line, right-aligned. */
	tbody :global(td.actions) {
		display: table-cell;
		text-align: right;
	}

	tbody :global(td.actions > * + *) {
		margin-left: var(--sp-2);
	}

	/* Names have no spaces: never split them mid-word. */
	tbody :global(td strong) {
		white-space: nowrap;
	}

	tbody :global(td.num) {
		text-align: right;
		font-variant-numeric: tabular-nums;
	}
</style>
