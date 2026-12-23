import { Alert, Badge, Button, Modal, ModalBody, ModalFooter, ModalHeader, Spinner } from 'flowbite-react';
import { FlagChange } from '../utils/describe';
import { Name } from './ChamberName';

type Props = {
  title: string;
  changes: FlagChange[];
  saving: boolean;
  error?: string;
  /** Set when the chamber changed underneath and the diff was recomputed. */
  rebased?: boolean;
  /** Flags the change rewrites that someone else changed meanwhile: saving replaces what they did. */
  overwrites?: string[];
  onCancel: () => void;
  onConfirm: () => void;
};

/** Shows exactly what a save will change and asks for confirmation. */
export const ConfirmChange = ({ title, changes, saving, error, rebased, overwrites, onCancel, onConfirm }: Props) => (
  <Modal show size="3xl" onClose={saving ? () => undefined : onCancel}>
    <ModalHeader>{title}</ModalHeader>
    <ModalBody>
      <div className="flex flex-col gap-4">
        {rebased && (
          <Alert color="warning">
            Someone else changed this chamber while you were editing. Your change has been re-applied to the latest
            version — please review it again.
            {overwrites && overwrites.length > 0 && (
              <>
                {' '}
                They also changed {overwrites.length === 1 ? 'a flag' : 'flags'} you are changing, and saving replaces
                what they did to {overwrites.length === 1 ? 'it' : 'them'}:{' '}
                {overwrites.map((name, i) => (
                  <span key={name}>
                    {i > 0 && ', '}
                    <Name>{name}</Name>
                  </span>
                ))}
                .
              </>
            )}
          </Alert>
        )}
        {error && <Alert color="failure">{error}</Alert>}
        {changes.length === 0 && <p className="text-slate">No changes.</p>}
        {changes.map((change) => (
          <section key={change.flag}>
            <h4 className="mb-1 flex items-center gap-2 font-semibold">
              <span className="[overflow-wrap:anywhere]">{change.flag}</span>{' '}
              <Badge color={change.kind === 'removed' ? 'failure' : 'gray'}>{change.kind}</Badge>
            </h4>
            <ul className="overflow-hidden rounded border border-line text-sm [overflow-wrap:anywhere]">
              {change.lines.map((line, i) => (
                <li
                  key={i}
                  className={
                    line.kind === 'add'
                      ? 'bg-blue/10 px-3 py-1'
                      : line.kind === 'remove'
                        ? 'bg-red/8 px-3 py-1 text-red line-through decoration-red/50'
                        : 'px-3 py-1 text-slate'
                  }
                >
                  {line.kind === 'add' ? '+ ' : line.kind === 'remove' ? '− ' : '  '}
                  {line.text}
                </li>
              ))}
            </ul>
          </section>
        ))}
      </div>
    </ModalBody>
    <ModalFooter>
      <Button color="light" onClick={onCancel} disabled={saving}>
        Cancel
      </Button>
      <Button onClick={onConfirm} disabled={saving || changes.length === 0}>
        {saving && <Spinner size="sm" className="mr-2" />}
        Confirm and save
      </Button>
    </ModalFooter>
  </Modal>
);
