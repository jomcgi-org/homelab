// Lint fixture. Nothing imports it.
export const renderRow = (row: string): string => row.trim();

export class Table {
  sortRows(rows: string[]): string[] {
    return [...rows].sort();
  }
}
