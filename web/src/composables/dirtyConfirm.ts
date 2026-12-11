import { ElMessageBox } from 'element-plus'

/**
 * Asks the user before discarding unsaved form edits. Attach it to a dialog's
 * before-close hook; resolves true when the caller should continue closing
 * (nothing changed or the user explicitly confirmed the discard).
 */
export async function confirmDiscard(dirty: () => boolean): Promise<boolean> {
  if (!dirty()) return true
  try {
    await ElMessageBox.confirm('有未保存的修改，确定关闭？', '放弃修改', {
      type: 'warning',
      confirmButtonText: '放弃修改并关闭',
      cancelButtonText: '继续编辑',
    })
    return true
  } catch {
    return false
  }
}

/**
 * Builds an el-dialog before-close handler that asks before discarding edits.
 * Footer cancel buttons keep closing directly by setting the model value.
 */
export function dialogGuard(dirty: () => boolean) {
  return async (done: () => void) => {
    if (await confirmDiscard(dirty)) done()
  }
}
