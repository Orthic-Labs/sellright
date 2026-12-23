/** Whether the fixed mobile checkout bar steps aside (#532). It never covers the express pay buttons: while their row is
 *  shown and any part of it is on screen, those buttons are the action in reach, so the bar yields; it returns once the row
 *  scrolls away. A row that is hidden (still loading, or no wallet on this device) or collapsed never moves the bar, so a
 *  store without express checkout sees no change. Layout only, no data. */
export interface RowBox { top: number; bottom: number; height: number }

export const barYields = (row: RowBox | null, shown: boolean, viewportHeight: number): boolean =>
	!!row && shown && row.height > 0 && row.bottom > 0 && row.top < viewportHeight;
