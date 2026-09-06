import type {
  EditorDocument,
  EditorInsertion,
} from '../../../../packages/contracts/src/editor.ts';
export type InsertionAnchor = EditorInsertion;
export interface EditorAdapter {
  getDocument(): EditorDocument;
  applyDocument(document: EditorDocument): void;
  focus(position?: number): void;
  captureInsertion(position?: number): InsertionAnchor;
  insertUploadedAsset(anchor: InsertionAnchor, text: string): boolean;
  cancelInsertion(anchor: InsertionAnchor): void;
  onChange(listener: (document: EditorDocument) => void): () => void;
  destroy(): void;
  // Existing writing-controller compatibility.
  capture(position?: number): InsertionAnchor;
  track(anchor: InsertionAnchor): InsertionAnchor;
  insertAt(anchor: InsertionAnchor, text: string): boolean;
  release(anchor: InsertionAnchor): void;
  insert(text: string): void;
  exportInsertion(anchor: InsertionAnchor): InsertionAnchor | undefined;
  importInsertion(anchor: InsertionAnchor): InsertionAnchor | undefined;
}
export function invalidateInsertion(anchor: InsertionAnchor) {
  anchor.valid = false;
}
