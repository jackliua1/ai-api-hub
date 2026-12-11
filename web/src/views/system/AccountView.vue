<script setup lang="ts">
import { ref, reactive } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { api } from '@/api/http'
import { useAuthStore } from '@/stores/auth'
import { formatDate, errorMessage } from '@/utils/format'
import PageHeader from '@/components/PageHeader.vue'
const auth = useAuthStore(), router = useRouter(), form = ref<FormInstance>(), busy = ref(false)
const values = reactive({ old_password: '', new_password: '', confirmation: '' })
const rules: FormRules = {
  old_password: [{ required: true, message: '请输入当前密码', trigger: 'blur' }],
  new_password: [{ required: true, min: 8, message: '新密码至少 8 个字符', trigger: 'blur' }],
  confirmation: [{ validator: (_rule, value, callback) => value === values.new_password ? callback() : callback(new Error('两次输入的密码不一致')), trigger: 'blur' }],
}
async function submit() {
  if (busy.value || !await form.value?.validate().catch(() => false)) return
  busy.value = true
  try {
    await api.put('/api/user/password', { old_password: values.old_password, new_password: values.new_password })
    auth.clear(); ElMessage.success('密码已修改，请使用新密码重新登录'); await router.replace('/login')
  } catch (error) { ElMessage.error(errorMessage(error)) }
  finally { busy.value = false }
}
</script>
<template><div class="page-stack"><PageHeader title="账户安全" description="管理个人登录信息与访问安全" /><section class="panel"><h2>当前账户</h2><el-descriptions :column="2" border style="margin-top: 24px"><el-descriptions-item label="管理员">{{ auth.user?.username }}</el-descriptions-item><el-descriptions-item label="角色">管理员</el-descriptions-item><el-descriptions-item label="上次登录">{{ formatDate(auth.user?.last_login_at) }}</el-descriptions-item><el-descriptions-item label="创建时间">{{ formatDate(auth.user?.created_at) }}</el-descriptions-item></el-descriptions></section><section class="panel"><h2>修改登录密码</h2><p class="muted">修改成功后，当前账户的所有登录会话将失效。</p><el-form ref="form" :model="values" :rules="rules" label-position="top" style="max-width: 440px; margin-top: 28px" @submit.prevent="submit"><el-form-item label="当前密码" prop="old_password"><el-input v-model="values.old_password" type="password" show-password autocomplete="current-password" /></el-form-item><el-form-item label="新密码" prop="new_password"><el-input v-model="values.new_password" type="password" show-password autocomplete="new-password" /></el-form-item><el-form-item label="确认新密码" prop="confirmation"><el-input v-model="values.confirmation" type="password" show-password autocomplete="new-password" /></el-form-item><el-button type="primary" native-type="submit" :loading="busy">更新密码</el-button></el-form></section></div></template>
