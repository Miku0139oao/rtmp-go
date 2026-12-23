<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import Toggle from '../lib/components/Toggle.svelte';
  import { formatDateTime, validatePassword, validateUsername } from '../lib/format';
  import { t } from '../lib/i18n/index.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import type { User, UserRole } from '../lib/types';

  let users = $state<User[]>([]);
  let loading = $state(true);
  let error = $state<string | null>(null);
  let togglePendingIds = $state<Record<number, boolean>>({});

  // Create modal
  let createOpen = $state(false);
  let createUsername = $state('');
  let createPassword = $state('');
  let createShowPassword = $state(false);
  let createRole = $state<UserRole>('user');
  let createError = $state<string | null>(null);
  let creating = $state(false);

  // Edit modal
  let editTarget = $state<User | null>(null);
  let editUsername = $state('');
  let editRole = $state<UserRole>('user');
  let editError = $state<string | null>(null);
  let editing = $state(false);

  // Reset password modal
  let resetTarget = $state<User | null>(null);
  let resetPassword = $state('');
  let resetShowPassword = $state(false);
  let resetError = $state<string | null>(null);
  let resetting = $state(false);

  // Deactivate confirm
  let deactivateTarget = $state<User | null>(null);

  // Delete confirm
  let deleteTarget = $state<User | null>(null);
  let deleting = $state(false);

  async function loadUsers() {
    if (users.length === 0) loading = true;
    error = null;
    try {
      const res = await api.listUsers();
      users = Array.isArray(res.users) ? res.users : [];
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      error = err instanceof Error ? err.message : t('users.errLoad');
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    loadUsers();
  });

  function isSelf(u: User): boolean {
    return authStore.user?.id === u.id;
  }

  function openCreateModal() {
    createUsername = '';
    createPassword = '';
    createShowPassword = false;
    createRole = 'user';
    createError = null;
    createOpen = true;
  }

  async function submitCreate(event: SubmitEvent) {
    event.preventDefault();
    createError = null;

    const userErr = validateUsername(createUsername);
    if (userErr) {
      createError = userErr;
      return;
    }
    const passErr = validatePassword(createPassword);
    if (passErr) {
      createError = passErr;
      return;
    }

    creating = true;
    try {
      const res = await api.createUser({
        username: createUsername.trim(),
        password: createPassword,
        role: createRole
      });
      users = [...users, res.user];
      createOpen = false;
      toast.success(t('users.toastCreated', { username: res.user.username }));
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        createError = t('users.errCreateDuplicate');
      } else {
        createError = err instanceof Error ? err.message : t('users.errCreate');
      }
    } finally {
      creating = false;
    }
  }

  function openEditModal(u: User) {
    editTarget = u;
    editUsername = u.username;
    editRole = u.role;
    editError = null;
  }

  async function submitEdit(event: SubmitEvent) {
    event.preventDefault();
    if (!editTarget) return;
    editError = null;

    const userErr = validateUsername(editUsername);
    if (userErr) {
      editError = userErr;
      return;
    }

    editing = true;
    try {
      const res = await api.updateUser(editTarget.id, {
        username: editUsername.trim(),
        role: editRole
      });
      users = users.map((u) => (u.id === res.user.id ? res.user : u));
      authStore.syncCurrentUser(res.user);
      toast.success(t('users.toastUpdated', { username: res.user.username }));
      editTarget = null;
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        editError = t('users.errEditDuplicate');
      } else {
        editError = err instanceof Error ? err.message : t('users.errEdit');
      }
    } finally {
      editing = false;
    }
  }

  function openResetModal(u: User) {
    resetTarget = u;
    resetPassword = '';
    resetShowPassword = false;
    resetError = null;
  }

  async function submitReset(event: SubmitEvent) {
    event.preventDefault();
    if (!resetTarget) return;
    resetError = null;

    const passErr = validatePassword(resetPassword);
    if (passErr) {
      resetError = passErr;
      return;
    }

    resetting = true;
    try {
      await api.updateUser(resetTarget.id, { password: resetPassword });
      toast.success(t('users.toastPasswordReset', { username: resetTarget.username }));
      resetTarget = null;
    } catch (err) {
      resetError = err instanceof Error ? err.message : t('users.errReset');
    } finally {
      resetting = false;
    }
  }

  function requestToggleActive(u: User, nextActive: boolean) {
    if (!nextActive) {
      deactivateTarget = u;
      return;
    }
    executeToggleActive(u, true);
  }

  async function executeToggleActive(u: User, nextActive: boolean) {
    togglePendingIds = { ...togglePendingIds, [u.id]: true };
    try {
      const res = await api.updateUser(u.id, { is_active: nextActive });
      users = users.map((item) => (item.id === res.user.id ? res.user : item));
      authStore.syncCurrentUser(res.user);
      toast.success(
        nextActive
          ? t('users.toastEnabled', { username: res.user.username })
          : t('users.toastDisabled', { username: res.user.username })
      );
      deactivateTarget = null;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('users.errToggle'));
    } finally {
      const next = { ...togglePendingIds };
      delete next[u.id];
      togglePendingIds = next;
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return;
    const target = deleteTarget;
    deleting = true;
    try {
      await api.deleteUser(target.id);
      users = users.filter((u) => u.id !== target.id);
      toast.success(t('users.toastDeleted', { username: target.username }));
      deleteTarget = null;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('users.errDelete'));
    } finally {
      deleting = false;
    }
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('users.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('users.subtitle')}
      </p>
    </div>

    <div class="flex w-full items-center gap-2 sm:w-auto sm:shrink-0">
      <button
        type="button"
        onclick={loadUsers}
        disabled={loading}
        class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
      <button
        type="button"
        onclick={openCreateModal}
        class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 sm:flex-none"
      >
        <Icon name="plus" size={16} />
        <span>{t('users.addUser')}</span>
      </button>
    </div>
  </div>

  <!-- Error -->
  {#if error}
    <div
      role="alert"
      class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
    >
      <div class="flex items-center gap-2.5">
        <Icon name="alert" size={18} class="text-rose-400" />
        <span>{error}</span>
      </div>
      <button
        type="button"
        onclick={loadUsers}
        class="inline-flex min-h-[36px] cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
      >
        <Icon name="refresh" size={14} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  <!-- Content -->
  <Card padding="p-0" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-white/8 bg-zinc-950/35 px-5 py-4 sm:px-6">
      <div class="flex items-center gap-2.5">
        <Icon name="users" size={18} class="text-emerald-400" />
        <h2 class="text-sm font-semibold text-zinc-100">{t('users.listTitle')}</h2>
      </div>
      <span class="font-mono-num rounded-full border border-white/10 bg-zinc-900 px-2.5 py-0.5 text-xs text-zinc-300">
        {users.length}
      </span>
    </div>
    {#if loading && users.length === 0}
      <div class="space-y-3 p-5 sm:p-6">
        {#each [1, 2, 3] as n (n)}
          <div class="h-14 animate-pulse rounded-xl bg-zinc-900"></div>
        {/each}
      </div>
    {:else if users.length === 0}
      <div class="flex flex-col items-center justify-center px-6 py-14 text-center">
        <div
          class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="users" size={22} />
        </div>
        <h2 class="text-sm font-semibold text-zinc-100">{t('users.emptyTitle')}</h2>
        <p class="mt-1.5 max-w-sm text-xs text-zinc-400">
          {t('users.emptyDesc')}
        </p>
      </div>
    {:else}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/45 text-xs font-medium text-zinc-400">
              <th class="px-6 py-3.5">{t('users.colUsername')}</th>
              <th class="px-4 py-3.5">{t('users.colRole')}</th>
              <th class="px-4 py-3.5">{t('users.colStatus')}</th>
              <th class="px-4 py-3.5">{t('users.colCreatedAt')}</th>
              <th class="px-6 py-3.5 text-right">{t('users.colActions')}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each users as u (u.id)}
              {const self = $derived(isSelf(u))}
              {const toggling = $derived(Boolean(togglePendingIds[u.id]))}
              <tr class="transition-colors hover:bg-white/4">
                <td class="px-6 py-4">
                  <div class="flex items-center gap-3">
                    <div
                      class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-800 text-xs font-semibold text-zinc-200 uppercase"
                    >
                      {u.username.slice(0, 2)}
                    </div>
                    <div class="flex min-w-0 items-center gap-2">
                      <span class="max-w-[200px] truncate font-medium text-zinc-100" title={u.username}>
                        {u.username}
                      </span>
                      {#if self}
                        <span class="shrink-0 rounded border border-sky-500/25 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300">
                          {t('users.selfBadge')}
                        </span>
                      {/if}
                    </div>
                  </div>
                </td>

                <td class="px-4 py-4">
                  <span
                    class={`inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ${
                      u.role === 'admin'
                        ? 'border-emerald-500/35 bg-emerald-500/12 text-emerald-300'
                        : 'border-white/12 bg-zinc-800/80 text-zinc-300'
                    }`}
                  >
                    <Icon name={u.role === 'admin' ? 'shield' : 'user'} size={12} />
                    <span>{u.role === 'admin' ? t('common.role.admin') : t('common.role.user')}</span>
                  </span>
                </td>

                <td class="px-4 py-4">
                  <div class="flex items-center gap-2.5">
                    <Toggle
                      size="sm"
                      checked={u.is_active}
                      loading={toggling}
                      label={t('users.toggleAria', { username: u.username })}
                      onchange={(next) => requestToggleActive(u, next)}
                    />
                    <span class={`text-xs whitespace-nowrap ${u.is_active ? 'text-emerald-300' : 'text-zinc-400'}`}>
                      {u.is_active ? t('users.statusActive') : t('common.disabled')}
                    </span>
                  </div>
                </td>

                <td class="font-mono-num px-4 py-4 text-xs text-zinc-400 whitespace-nowrap">
                  {formatDateTime(u.created_at)}
                </td>

                <td class="px-6 py-4">
                  <div class="flex items-center justify-end gap-1">
                    <button
                      type="button"
                      onclick={() => openResetModal(u)}
                      class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium whitespace-nowrap text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                    >
                      <Icon name="lock" size={13} />
                      <span>{t('users.resetPassword')}</span>
                    </button>
                    <button
                      type="button"
                      onclick={() => openEditModal(u)}
                      class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium whitespace-nowrap text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                    >
                      <Icon name="edit" size={13} />
                      <span>{t('common.edit')}</span>
                    </button>
                    <button
                      type="button"
                      disabled={self}
                      title={self ? t('users.cannotDeleteSelf') : t('users.deleteUserTitle', { username: u.username })}
                      onclick={() => (deleteTarget = u)}
                      class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium whitespace-nowrap text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 disabled:cursor-not-allowed disabled:opacity-35 disabled:hover:bg-transparent"
                    >
                      <Icon name="trash" size={13} />
                      <span>{t('common.delete')}</span>
                    </button>
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      <!-- Mobile cards -->
      <div class="divide-y divide-white/8 md:hidden">
        {#each users as u (u.id)}
          {const self = $derived(isSelf(u))}
          {const toggling = $derived(Boolean(togglePendingIds[u.id]))}
          <div class="space-y-3 p-4">
            <div class="flex items-start justify-between gap-2.5">
              <div class="flex min-w-0 items-center gap-2.5">
                <div
                  class="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-800 text-xs font-semibold text-zinc-200 uppercase"
                >
                  {u.username.slice(0, 2)}
                </div>
                <div class="min-w-0">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="truncate font-medium text-zinc-100" title={u.username}>{u.username}</span>
                    {#if self}
                      <span class="shrink-0 rounded border border-sky-500/25 bg-sky-500/10 px-1.5 py-0.5 text-[10px] whitespace-nowrap text-sky-300">
                        {t('users.selfBadge')}
                      </span>
                    {/if}
                  </div>
                  <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1">
                    <span
                      class={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap ${
                        u.role === 'admin'
                          ? 'border-emerald-500/35 bg-emerald-500/12 text-emerald-300'
                          : 'border-white/12 bg-zinc-800/80 text-zinc-300'
                      }`}
                    >
                      <Icon name={u.role === 'admin' ? 'shield' : 'user'} size={11} />
                      <span>{u.role === 'admin' ? t('common.role.admin') : t('common.role.user')}</span>
                    </span>
                    <span class="font-mono-num text-[11px] text-zinc-400">
                      {formatDateTime(u.created_at)}
                    </span>
                  </div>
                </div>
              </div>

              <Toggle
                size="sm"
                checked={u.is_active}
                loading={toggling}
                label={t('users.toggleAria', { username: u.username })}
                onchange={(next) => requestToggleActive(u, next)}
              />
            </div>

            <div class="flex flex-wrap items-center gap-2 pt-1">
              <button
                type="button"
                onclick={() => openResetModal(u)}
                class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900 px-3 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
              >
                <Icon name="lock" size={13} />
                <span>{t('users.resetPassword')}</span>
              </button>
              <button
                type="button"
                onclick={() => openEditModal(u)}
                class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900 px-3 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
              >
                <Icon name="edit" size={13} />
                <span>{t('common.edit')}</span>
              </button>
              <button
                type="button"
                disabled={self}
                onclick={() => (deleteTarget = u)}
                class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-rose-500/25 bg-rose-500/10 px-3 text-xs font-medium whitespace-nowrap text-rose-200 transition-colors hover:bg-rose-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 disabled:cursor-not-allowed disabled:opacity-35"
              >
                <Icon name="trash" size={13} />
                <span>{t('common.delete')}</span>
              </button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </Card>
</div>

<!-- Create User Modal -->
<Modal
  open={createOpen}
  title={t('users.createTitle')}
  description={t('users.createDesc')}
  onclose={() => {
    if (!creating) createOpen = false;
  }}
  dismissible={!creating}
>
  <form id="create-user-form" onsubmit={submitCreate} class="space-y-4" novalidate>
    {#if createError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 text-rose-400" />
        <span>{createError}</span>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="u-create-name" class="block text-sm font-medium text-zinc-200">{t('login.usernameLabel')}</label>
      <input
        id="u-create-name"
        type="text"
        data-autofocus
        autocomplete="off"
        autocapitalize="none"
        spellcheck="false"
        bind:value={createUsername}
        placeholder={t('users.usernamePlaceholder')}
        class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="u-create-pass" class="block text-sm font-medium text-zinc-200">{t('login.passwordLabel')}</label>
      <div class="relative">
        <input
          id="u-create-pass"
          type={createShowPassword ? 'text' : 'password'}
          autocomplete="new-password"
          bind:value={createPassword}
          placeholder={t('users.passwordPlaceholder')}
          class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
        <button
          type="button"
          onclick={() => (createShowPassword = !createShowPassword)}
          aria-label={createShowPassword ? t('common.hidePassword') : t('common.showPassword')}
          aria-pressed={createShowPassword}
          class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
        >
          <Icon name={createShowPassword ? 'eye-off' : 'eye'} size={16} />
        </button>
      </div>
    </div>

    <div class="space-y-1.5">
      <label for="u-create-role" class="block text-sm font-medium text-zinc-200">{t('users.roleLabel')}</label>
      <select
        id="u-create-role"
        bind:value={createRole}
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      >
        <option value="user">{t('users.roleUserDesc')}</option>
        <option value="admin">{t('users.roleAdminDesc')}</option>
      </select>
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={creating}
      onclick={() => (createOpen = false)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="create-user-form"
      disabled={creating}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if creating}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{t('users.createSubmit')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Edit User Modal -->
<Modal
  open={editTarget !== null}
  title={editTarget ? t('users.editTitle', { username: editTarget.username }) : t('users.editTitleFallback')}
  onclose={() => {
    if (!editing) editTarget = null;
  }}
  dismissible={!editing}
>
  <form id="edit-user-form" onsubmit={submitEdit} class="space-y-4" novalidate>
    {#if editError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 text-rose-400" />
        <span>{editError}</span>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="u-edit-name" class="block text-sm font-medium text-zinc-200">{t('login.usernameLabel')}</label>
      <input
        id="u-edit-name"
        type="text"
        data-autofocus
        autocomplete="off"
        spellcheck="false"
        bind:value={editUsername}
        class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="u-edit-role" class="block text-sm font-medium text-zinc-200">{t('users.roleLabel')}</label>
      <select
        id="u-edit-role"
        bind:value={editRole}
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      >
        <option value="user">{t('common.role.user')}</option>
        <option value="admin">{t('common.role.admin')}</option>
      </select>
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={editing}
      onclick={() => (editTarget = null)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="edit-user-form"
      disabled={editing}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if editing}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{t('common.saveChanges')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Reset Password Modal -->
<Modal
  open={resetTarget !== null}
  title={resetTarget ? t('users.resetTitle', { username: resetTarget.username }) : t('users.resetTitleFallback')}
  description={t('users.resetDesc')}
  size="sm"
  onclose={() => {
    if (!resetting) resetTarget = null;
  }}
  dismissible={!resetting}
>
  <form id="reset-pass-form" onsubmit={submitReset} class="space-y-4" novalidate>
    {#if resetError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 text-rose-400" />
        <span>{resetError}</span>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="u-reset-pass" class="block text-sm font-medium text-zinc-200">{t('users.newPasswordLabel')}</label>
      <div class="relative">
        <input
          id="u-reset-pass"
          type={resetShowPassword ? 'text' : 'password'}
          data-autofocus
          autocomplete="new-password"
          bind:value={resetPassword}
          placeholder={t('users.newPasswordPlaceholder')}
          class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
        <button
          type="button"
          onclick={() => (resetShowPassword = !resetShowPassword)}
          aria-label={resetShowPassword ? t('common.hidePassword') : t('common.showPassword')}
          aria-pressed={resetShowPassword}
          class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
        >
          <Icon name={resetShowPassword ? 'eye-off' : 'eye'} size={16} />
        </button>
      </div>
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={resetting}
      onclick={() => (resetTarget = null)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="reset-pass-form"
      disabled={resetting}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if resetting}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{t('users.updatePassword')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Deactivate Confirm Dialog -->
<ConfirmDialog
  open={deactivateTarget !== null}
  title={t('users.confirmDeactivateTitle')}
  message={deactivateTarget
    ? t('users.confirmDeactivateMsg', { username: deactivateTarget.username })
    : ''}
  confirmLabel={t('users.confirmDeactivateBtn')}
  tone="warning"
  busy={deactivateTarget ? Boolean(togglePendingIds[deactivateTarget.id]) : false}
  onconfirm={() => {
    if (deactivateTarget) executeToggleActive(deactivateTarget, false);
  }}
  oncancel={() => (deactivateTarget = null)}
/>

<!-- Delete Confirm Dialog -->
<ConfirmDialog
  open={deleteTarget !== null}
  title={t('users.confirmDeleteTitle')}
  message={deleteTarget
    ? t('users.confirmDeleteMsg', { username: deleteTarget.username })
    : ''}
  confirmLabel={t('common.confirmDelete')}
  busy={deleting}
  onconfirm={confirmDelete}
  oncancel={() => {
    if (!deleting) deleteTarget = null;
  }}
/>
