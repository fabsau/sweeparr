import { useEffect, useId, useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useNestedStableList, useStableList } from "../utils/listKeys";
import { Checkbox, InfoPopover, NumberStepper, SelectMenu } from "./Controls";
import type { components } from "../generated/openapi";
type Mapping = components["schemas"]["TransferMapping"];
type Task = components["schemas"]["TransferTask"];
function TextField(props: {
  label: string;
  value: string;
  disabled: boolean;
  onChange: (value: string) => void;
  help?: string;
}) {
  const { label, value, disabled, onChange, help } = props;
  const id = useId();
  return (
    <div className="field">
      <div className="field-label-row">
        <label htmlFor={id}>{label}</label>
        {help && <InfoPopover text={help} />}
      </div>
      <input
        id={id}
        value={value}
        disabled={disabled}
        maxLength={4096}
        onChange={(event) => onChange(event.target.value)}
      />
    </div>
  );
}
const lines = (text: string) =>
  text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);

function LineListField({
  label,
  value,
  disabled,
  onChange,
  help,
}: {
  label: string;
  value: string[];
  disabled: boolean;
  onChange: (value: string[]) => void;
  help: string;
}) {
  const id = useId();
  const [text, setText] = useState(value.join("\n"));
  const [focused, setFocused] = useState(false);
  useEffect(() => {
    if (!focused) setText(value.join("\n"));
  }, [value, focused]);
  return (
    <div className="field">
      <div className="field-label-row">
        <label htmlFor={id}>{label}</label>
        <InfoPopover text={help} />
      </div>
      <textarea
        id={id}
        rows={3}
        value={text}
        disabled={disabled}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
        onChange={(event) => {
          setText(event.target.value);
          onChange(lines(event.target.value));
        }}
      />
    </div>
  );
}

export function MappingEditor({
  mappings,
  tasks,
  disabled,
  onChange,
}: {
  mappings: Mapping[];
  tasks: Task[];
  disabled: boolean;
  onChange: (mappings: Mapping[]) => void;
}) {
  const { t } = useTranslation();
  const stableMappings = useStableList(mappings);
  const patch = (index: number, value: Partial<Mapping>) =>
    onChange(mappings.map((mapping, pos) => (pos === index ? { ...mapping, ...value } : mapping)));
  return (
    <div className="form-section">
      {stableMappings.map(({ item: mapping, index, key }) => (
        <fieldset className="transfer-editor" key={key} disabled={disabled}>
          <legend>
            {t("transfers.mapping")} {index + 1}
          </legend>
          <div className="field-grid">
            <div className="field">
              <span className="field-label-row">
                {t("transfers.analysis_mode")}
                <InfoPopover text={t("transfers.analysis_mode_help")} />
              </span>
              <SelectMenu
                ariaLabel={t("transfers.analysis_mode")}
                value={mapping.analysis_mode || "required"}
                disabled={disabled}
                options={["required", "none"].map((value) => ({ value, label: t(`transfers.analysis_${value}`) }))}
                onChange={(value) => patch(index, { analysis_mode: value as Mapping["analysis_mode"] })}
              />
            </div>
            {(
              [
                ["start_size_gib", 0, 100000, 0.1],
                ["check_interval_minutes", 0, 1440, 1],
                ["remove_empty_dir_depth", 0, 64, 1],
              ] as const
            ).map(([field, min, max, step]) => (
              <div className="field" key={field}>
                <span className="field-label-row">
                  {t(`transfers.${field}`)}
                  <InfoPopover text={t(`transfers.${field}_help`)} />
                </span>
                <NumberStepper
                  value={mapping[field]}
                  min={min}
                  max={max}
                  step={step}
                  disabled={disabled}
                  ariaLabel={t(`transfers.${field}`)}
                  onChange={(value) => patch(index, { [field]: value })}
                />
              </div>
            ))}
            <TextField
              label={t("transfers.source")}
              value={mapping.source}
              disabled={disabled}
              onChange={(source) => patch(index, { source })}
            />
            <TextField
              label={t("transfers.remote")}
              value={mapping.remote}
              disabled={disabled}
              onChange={(remote) => patch(index, { remote })}
            />
            <TextField
              label={t("transfers.destination")}
              value={mapping.destination}
              disabled={disabled}
              onChange={(destination) => patch(index, { destination })}
            />
            <TextField
              label={t("transfers.verified_mount")}
              help={t("transfers.verified_mount_help")}
              value={mapping.verified_remote_mount}
              disabled={disabled}
              onChange={(verified_remote_mount) => patch(index, { verified_remote_mount })}
            />
            <LineListField
              label={t("transfers.accounts")}
              value={mapping.service_accounts || []}
              disabled={disabled}
              help={t("transfers.accounts_help")}
              onChange={(service_accounts) => patch(index, { service_accounts })}
            />
            <LineListField
              label={t("transfers.exclusions")}
              value={mapping.exclude || []}
              disabled={disabled}
              help={t("transfers.list_help")}
              onChange={(exclude) => patch(index, { exclude })}
            />
          </div>
          <div className="field">
            <span>{t("transfers.after_upload_task")}</span>
            <SelectMenu
              ariaLabel={t("transfers.after_upload_task")}
              value={mapping.after_upload_task}
              disabled={disabled}
              onChange={(after_upload_task) => patch(index, { after_upload_task })}
              options={[
                { value: "", label: t("transfers.no_followup") },
                ...tasks.map((task) => ({ value: task.name, label: task.name })),
              ]}
            />
          </div>
          <Checkbox
            checked={mapping.unthrottled}
            disabled={disabled}
            onChange={(unthrottled) => patch(index, { unthrottled })}
            label={t("transfers.unthrottled")}
          />
          <RcloneOptionsEditor
            options={mapping.rclone_options || {}}
            disabled={disabled}
            onChange={(rclone_options) => patch(index, { rclone_options })}
          />
          <ErrorRulesEditor
            rules={mapping.error_rules || []}
            disabled={disabled}
            onChange={(error_rules) => patch(index, { error_rules })}
          />
          <div className="modal-actions">
            <button
              type="button"
              className="btn btn-sm btn-danger"
              onClick={() => onChange(mappings.filter((_, pos) => pos !== index))}
            >
              <Trash2 size={14} />
              {t("queue.remove")}
            </button>
          </div>
        </fieldset>
      ))}
      <div className="modal-actions">
        <button
          type="button"
          className="btn btn-sm"
          disabled={disabled || mappings.length >= 32}
          onClick={() =>
            onChange([
              ...mappings,
              {
                analysis_mode: "required",
                source: "",
                remote: "",
                destination: "",
                verified_remote_mount: "",
                service_accounts: [],
                exclude: [],
                start_size_gib: 0,
                check_interval_minutes: 1,
                remove_empty_dir_depth: 0,
                unthrottled: false,
                rclone_options: {},
                error_rules: [],
                after_upload_task: "",
              },
            ])
          }
        >
          <Plus size={14} />
          {t("transfers.add_mapping")}
        </button>
      </div>
    </div>
  );
}

export function TaskEditor({
  tasks,
  disabled,
  onChange,
}: {
  tasks: Task[];
  disabled: boolean;
  onChange: (tasks: Task[]) => void;
}) {
  const { t } = useTranslation();
  const stableTasks = useStableList(tasks);
  const nestedTargets = useNestedStableList();
  const patch = (index: number, value: Partial<Task>) =>
    onChange(tasks.map((task, pos) => (pos === index ? { ...task, ...value } : task)));
  return (
    <div className="form-section">
      {stableTasks.map(({ item: task, index, key }) => {
        const targets = task.targets || [];
        const stableTargets = nestedTargets(key, targets);
        return (
          <fieldset className="transfer-editor" key={key} disabled={disabled}>
            <legend>{task.name || `${t("transfers.task")} ${index + 1}`}</legend>
            <div className="field-grid">
              <TextField
                label={t("transfers.task_name")}
                value={task.name}
                disabled={disabled}
                onChange={(name) => patch(index, { name })}
              />
              <div className="field">
                <span>{t("upload.operation")}</span>
                <SelectMenu
                  ariaLabel={t("upload.operation")}
                  value={task.kind}
                  disabled={disabled}
                  options={["replication", "move", "whiteout"].map((value) => ({
                    value,
                    label: t(`upload.kind.${value}`),
                  }))}
                  onChange={(kind) =>
                    patch(index, {
                      kind,
                      mirror: false,
                      allow_unanalyzed_media: false,
                      allow_tree_deletes: false,
                      marker_dir: "",
                      source: { remote: "", prefix: "" },
                    })
                  }
                />
              </div>
              <div className="field">
                <span className="field-label-row">
                  {t("transfers.every_minutes")}
                  <InfoPopover text={t("transfers.interval_help")} />
                </span>
                <NumberStepper
                  value={task.every_minutes}
                  min={0}
                  max={43200}
                  step={15}
                  disabled={disabled}
                  ariaLabel={t("transfers.every_minutes")}
                  onChange={(every_minutes) => patch(index, { every_minutes })}
                />
              </div>
              <div className="field">
                <span className="field-label-row">
                  {t("transfers.delete_limit")}
                  <InfoPopover text={t("transfers.delete_limit_help")} />
                </span>
                <NumberStepper
                  value={task.max_deletes}
                  min={0}
                  max={1000}
                  disabled={disabled}
                  ariaLabel={t("transfers.delete_limit")}
                  onChange={(max_deletes) => patch(index, { max_deletes })}
                />
              </div>
              {task.kind === "whiteout" ? (
                <TextField
                  label={t("transfers.marker_dir")}
                  value={task.marker_dir}
                  disabled={disabled}
                  onChange={(marker_dir) => patch(index, { marker_dir })}
                />
              ) : (
                <>
                  <TextField
                    label={t("transfers.source_remote")}
                    value={task.source.remote}
                    disabled={disabled}
                    onChange={(remote) => patch(index, { source: { ...task.source, remote } })}
                  />
                  <TextField
                    label={t("transfers.source_prefix")}
                    value={task.source.prefix}
                    disabled={disabled}
                    onChange={(prefix) => patch(index, { source: { ...task.source, prefix } })}
                  />
                </>
              )}
            </div>
            {stableTargets.map(({ item: target, index: pos, key: targetKey }) => (
              <div className="transfer-target" key={targetKey}>
                <TextField
                  label={t("transfers.remote")}
                  value={target.remote}
                  disabled={disabled}
                  onChange={(remote) =>
                    patch(index, { targets: targets.map((entry, i) => (i === pos ? { ...entry, remote } : entry)) })
                  }
                />
                <TextField
                  label={t("transfers.destination")}
                  value={target.prefix}
                  disabled={disabled}
                  onChange={(prefix) =>
                    patch(index, { targets: targets.map((entry, i) => (i === pos ? { ...entry, prefix } : entry)) })
                  }
                />
                <button
                  type="button"
                  className="btn btn-sm btn-danger"
                  aria-label={t("transfers.remove_target")}
                  onClick={() => patch(index, { targets: targets.filter((_, i) => i !== pos) })}
                >
                  <Trash2 size={14} />
                </button>
              </div>
            ))}
            {task.kind !== "whiteout" &&
              stableTargets.map(({ item: target, index: pos, key: targetKey }) => (
                <LineListField
                  key={`${targetKey}-accounts`}
                  label={`${t("transfers.accounts")} · ${target.remote || t("transfers.remote")}`}
                  value={target.service_accounts || []}
                  disabled={disabled}
                  help={t("transfers.accounts_help")}
                  onChange={(service_accounts) =>
                    patch(index, {
                      targets: targets.map((entry, i) => (i === pos ? { ...entry, service_accounts } : entry)),
                    })
                  }
                />
              ))}
            <RcloneOptionsEditor
              options={task.rclone_options || {}}
              disabled={disabled}
              onChange={(rclone_options) => patch(index, { rclone_options })}
            />
            <LineListField
              label={t("transfers.exclusions")}
              value={task.exclude || []}
              disabled={disabled}
              help={t("transfers.list_help")}
              onChange={(exclude) => patch(index, { exclude })}
            />
            <button
              type="button"
              className="btn btn-sm"
              disabled={(task.targets?.length || 0) >= (task.kind === "move" ? 1 : 8)}
              onClick={() => patch(index, { targets: [...(task.targets || []), { remote: "", prefix: "" }] })}
            >
              <Plus size={14} />
              {t("transfers.add_target")}
            </button>
            <div className="action-group transfer-flags">
              <Checkbox
                checked={task.dry_run}
                disabled={disabled}
                onChange={(dry_run) => patch(index, { dry_run })}
                label={t("settings.dry_run")}
              />
              {task.kind === "move" && (
                <Checkbox
                  checked={Boolean(task.allow_unanalyzed_media)}
                  disabled={disabled}
                  onChange={(allow_unanalyzed_media) => patch(index, { allow_unanalyzed_media })}
                  label={t("transfers.allow_unanalyzed_media")}
                />
              )}
              {task.kind === "replication" ? (
                <Checkbox
                  checked={task.mirror}
                  disabled={disabled}
                  onChange={(mirror) => patch(index, { mirror })}
                  label={t("transfers.mirror")}
                />
              ) : (
                task.kind === "whiteout" && (
                  <Checkbox
                    checked={task.allow_tree_deletes}
                    disabled={disabled}
                    onChange={(allow_tree_deletes) => patch(index, { allow_tree_deletes })}
                    label={t("transfers.tree_deletes")}
                  />
                )
              )}
            </div>
            <div className="modal-actions">
              <button
                type="button"
                className="btn btn-sm btn-danger"
                onClick={() => onChange(tasks.filter((_, pos) => pos !== index))}
              >
                <Trash2 size={14} />
                {t("queue.remove")}
              </button>
            </div>
          </fieldset>
        );
      })}
      <div className="modal-actions">
        <button
          type="button"
          className="btn btn-sm"
          disabled={disabled || tasks.length >= 16}
          onClick={() =>
            onChange([
              ...tasks,
              {
                name: "",
                kind: "replication",
                source: { remote: "", prefix: "" },
                targets: [{ remote: "", prefix: "" }],
                marker_dir: "",
                every_minutes: 0,
                max_deletes: 100,
                mirror: false,
                dry_run: true,
                allow_unanalyzed_media: false,
                allow_tree_deletes: false,
                rclone_options: {},
                exclude: [],
              },
            ])
          }
        >
          <Plus size={14} />
          {t("transfers.add_task")}
        </button>
      </div>
    </div>
  );
}

type Options = NonNullable<Mapping["rclone_options"]>;
type Rule = NonNullable<Mapping["error_rules"]>[number];

function RcloneOptionRow({
  name,
  value,
  disabled,
  onChange,
  onRemove,
}: {
  name: string;
  value: string | number | boolean;
  disabled: boolean;
  onChange: (name: string, value: string | number | boolean) => void;
  onRemove: () => void;
}) {
  const { t } = useTranslation();
  const [key, setKey] = useState(name);
  const [text, setText] = useState(String(value));
  useEffect(() => {
    setKey(name);
    setText(String(value));
  }, [name, value]);
  function commit() {
    let scalar: string | number | boolean = text;
    try {
      const parsed: unknown = JSON.parse(text);
      if (typeof parsed === "boolean" || typeof parsed === "number" || typeof parsed === "string") scalar = parsed;
    } catch {}
    onChange(key, scalar);
  }
  return (
    <div className="transfer-target">
      <label className="field">
        <span>{t("transfers.option_name")}</span>
        <input
          disabled={disabled}
          value={key}
          maxLength={64}
          onChange={(event) => setKey(event.target.value)}
          onBlur={commit}
        />
      </label>
      <label className="field">
        <span>{t("transfers.option_value")}</span>
        <input
          disabled={disabled}
          value={text}
          maxLength={256}
          onChange={(event) => setText(event.target.value)}
          onBlur={commit}
        />
      </label>
      <button
        type="button"
        className="btn btn-sm btn-danger"
        disabled={disabled}
        aria-label={t("queue.remove")}
        onClick={onRemove}
      >
        <Trash2 size={14} />
      </button>
    </div>
  );
}

function RcloneOptionsEditor({
  options,
  disabled,
  onChange,
}: {
  options: Options;
  disabled: boolean;
  onChange: (options: Options) => void;
}) {
  const { t } = useTranslation();
  const entries = Object.entries(options);
  const stableEntries = useStableList(entries);
  return (
    <div className="form-section">
      <div className="field-label-row">
        <h4>{t("transfers.rclone_options")}</h4>
        <InfoPopover text={t("transfers.rclone_options_help")} />
      </div>
      {stableEntries.map(({ item: [key, value], key: rowKey }) => (
        <RcloneOptionRow
          key={rowKey}
          name={key}
          value={value}
          disabled={disabled}
          onChange={(name, next) =>
            onChange(
              Object.fromEntries(entries.map(([old, previous]) => (old === key ? [name, next] : [old, previous]))),
            )
          }
          onRemove={() => onChange(Object.fromEntries(entries.filter(([name]) => name !== key)))}
        />
      ))}
      <button
        type="button"
        className="btn btn-sm"
        disabled={disabled || entries.length >= 32}
        onClick={() => {
          let key = "Transfers";
          let n = 1;
          while (key in options) key = `Option${n++}`;
          onChange({ ...options, [key]: 8 });
        }}
      >
        <Plus size={14} />
        {t("transfers.add_option")}
      </button>
    </div>
  );
}

function ErrorRulesEditor({
  rules,
  disabled,
  onChange,
}: {
  rules: Rule[];
  disabled: boolean;
  onChange: (rules: Rule[]) => void;
}) {
  const { t } = useTranslation();
  const stableRules = useStableList(rules);
  const patch = (index: number, value: Partial<Rule>) =>
    onChange(rules.map((rule, pos) => (pos === index ? { ...rule, ...value } : rule)));
  return (
    <div className="form-section">
      <div className="field-label-row">
        <h4>{t("transfers.error_rules")}</h4>
        <InfoPopover text={t("transfers.error_rules_help")} />
      </div>
      {stableRules.map(({ item: rule, index, key }) => (
        <div className="ro-info-card" key={key}>
          <TextField
            label={t("transfers.error_pattern")}
            value={rule.pattern}
            disabled={disabled}
            onChange={(pattern) => patch(index, { pattern })}
          />
          <div className="field-grid">
            {(
              [
                ["count", 100],
                ["window_seconds", 86400],
                ["cooldown_minutes", 43200],
              ] as const
            ).map(([field, max]) => (
              <div className="field" key={field}>
                <span>{t(`transfers.rule_${field}`)}</span>
                <NumberStepper
                  value={rule[field]}
                  min={1}
                  max={max}
                  disabled={disabled}
                  ariaLabel={t(`transfers.rule_${field}`)}
                  onChange={(value) => patch(index, { [field]: value })}
                />
              </div>
            ))}
          </div>
          <button
            type="button"
            className="btn btn-sm btn-danger"
            disabled={disabled}
            onClick={() => onChange(rules.filter((_, pos) => pos !== index))}
          >
            <Trash2 size={14} />
            {t("queue.remove")}
          </button>
        </div>
      ))}
      <button
        type="button"
        className="btn btn-sm"
        disabled={disabled || rules.length >= 16}
        onClick={() => onChange([...rules, { pattern: "", count: 3, window_seconds: 3600, cooldown_minutes: 60 }])}
      >
        <Plus size={14} />
        {t("transfers.add_rule")}
      </button>
    </div>
  );
}
