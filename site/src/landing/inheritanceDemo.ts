import { byId } from './dom';
import { chambers } from './inheritance';

const controls = {
  on: byId('defined-on', HTMLInputElement),
  override: byId('override', HTMLInputElement),
  sealed: byId('sealed', HTMLInputElement),
};

function show(): void {
  const rows = document.querySelectorAll('.room');
  chambers({
    on: controls.on.checked,
    override: controls.override.checked,
    sealed: controls.sealed.checked,
  }).forEach(({ on, sealed, own, why }, i) => {
    const row = rows[i];
    row?.classList.toggle('on', on);
    row?.classList.toggle('sealed', sealed);
    row?.classList.toggle('own', own);
    row?.querySelector('b')?.replaceChildren(on ? 'On' : 'Off');
    row?.querySelector('span')?.replaceChildren(why);
  });
}

for (const control of Object.values(controls)) control.addEventListener('input', show);
// A browser may restore the controls of a visitor who comes back.
show();
