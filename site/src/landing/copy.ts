import { byId } from './dom';

const button = byId('copy', HTMLButtonElement);
const command = byId('command', HTMLElement);

button.addEventListener('click', () => {
  const said = (text: string) => {
    button.textContent = text;
    setTimeout(() => (button.textContent = 'Copy'), 1600);
  };
  navigator.clipboard.writeText(command.innerText).then(
    () => said('Copied'),
    // The browser refused the clipboard, so leave the visitor one keystroke from it.
    () => {
      getSelection()?.selectAllChildren(command);
      said('Selected');
    },
  );
});
