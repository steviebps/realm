import { byId } from './dom';

const tabs = [...byId('tabs', HTMLElement).querySelectorAll('button')];

function select(tab: HTMLButtonElement): void {
  for (const other of tabs) {
    const selected = other === tab;
    other.ariaSelected = String(selected);
    other.tabIndex = selected ? 0 : -1;
    byId(other.getAttribute('aria-controls') ?? '', HTMLElement).hidden = !selected;
  }
}

tabs.forEach((tab, i) => {
  tab.addEventListener('click', () => select(tab));
  tab.addEventListener('keydown', ({ key }) => {
    const step = { ArrowRight: 1, ArrowLeft: -1 }[key];
    const next = step && tabs.at((i + step) % tabs.length);
    if (!next) return;
    select(next);
    next.focus();
  });
});
