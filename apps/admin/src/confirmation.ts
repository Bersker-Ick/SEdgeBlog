import { shallowRef } from 'vue';
export const confirmation = shallowRef<{
  message: string;
  resolve: (answer: boolean) => void;
} | null>(null);
export function confirmAction(message: string): Promise<boolean> {
  confirmation.value?.resolve(false);
  return new Promise((resolve) => {
    confirmation.value = { message, resolve };
  });
}
export function answerConfirmation(answer: boolean) {
  const pending = confirmation.value;
  confirmation.value = null;
  pending?.resolve(answer);
}
