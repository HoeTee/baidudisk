import {useCallback, useEffect, useState} from 'react'
import {VStack, HStack} from '@astryxdesign/core/Layout'
import {Heading, Text} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {Switch} from '@astryxdesign/core/Switch'
import {TextInput} from '@astryxdesign/core/TextInput'
import {NumberInput} from '@astryxdesign/core/NumberInput'
import {
  deleteUserDownload,
  getControlsPolicy,
  getFileControl,
  putControlsPolicy,
  putFileControl,
  putUserDownload,
  type ControlsPolicy,
} from '../session'

function failureText(status: number) {
  if (status === 403) {
    return '没有权限修改这条规则。'
  }
  if (status === 400) {
    return '规则没有被接受。'
  }
  return '保存没有完成。'
}

export default function TransferControls({
  token,
  fileId,
  fileName,
  onLogout,
  onError,
}: {
  token: string
  fileId: string | null
  fileName: string | null
  onLogout: () => void
  onError: (message: string) => void
}) {
  const [policy, setPolicy] = useState<ControlsPolicy | null>(null)
  const [isSavingPolicy, setIsSavingPolicy] = useState(false)
  const [downloadAllowed, setDownloadAllowed] = useState(true)
  const [maxDownloads, setMaxDownloads] = useState<number | null>(null)
  const [downloadsUsed, setDownloadsUsed] = useState(0)
  const [isSavingFile, setIsSavingFile] = useState(false)
  const [userId, setUserId] = useState('')
  const [userAllowed, setUserAllowed] = useState(true)
  const [isSavingUser, setIsSavingUser] = useState(false)
  const [note, setNote] = useState('')

  const loadPolicy = useCallback(async () => {
    const result = await getControlsPolicy(token)
    if (result.status === 401) {
      onLogout()
      return
    }
    if (!result.policy) {
      onError('读取组织策略失败。')
      return
    }
    setPolicy(result.policy)
  }, [onError, onLogout, token])

  useEffect(() => {
    void loadPolicy()
  }, [loadPolicy])

  useEffect(() => {
    if (!fileId) {
      return
    }
    let live = true
    void getFileControl(token, fileId).then((result) => {
      if (!live) {
        return
      }
      if (result.status === 401) {
        onLogout()
        return
      }
      if (!result.rule) {
        onError('读取文件规则失败。')
        return
      }
      setDownloadAllowed(result.rule.download_allowed)
      setMaxDownloads(result.rule.max_downloads_per_user)
      setDownloadsUsed(result.rule.downloads_used)
    })
    return () => {
      live = false
    }
  }, [fileId, onError, onLogout, token])

  const changePolicy = async (next: ControlsPolicy) => {
    setPolicy(next)
    setNote('')
    setIsSavingPolicy(true)
    try {
      const result = await putControlsPolicy(token, {
        watermark_enabled: next.watermark_enabled,
        downloads_enabled: next.downloads_enabled,
      })
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        onError(failureText(result.status))
        await loadPolicy()
        return
      }
      onError('')
      setNote('组织策略已保存。')
    } finally {
      setIsSavingPolicy(false)
    }
  }

  const saveFile = async () => {
    if (!fileId) {
      onError('先在列表里选择一个文件。')
      return
    }
    setNote('')
    setIsSavingFile(true)
    try {
      const result = await putFileControl(token, fileId, {
        download_allowed: downloadAllowed,
        max_downloads_per_user: maxDownloads,
      })
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        onError(failureText(result.status))
        return
      }
      onError('')
      setNote('文件规则已保存。已有的下载计数不会清零。')
    } finally {
      setIsSavingFile(false)
    }
  }

  const saveUser = async () => {
    const id = userId.trim()
    if (!id) {
      onError('先填写用户 ID。')
      return
    }
    setNote('')
    setIsSavingUser(true)
    try {
      const result = await putUserDownload(token, id, userAllowed)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        onError(failureText(result.status))
        return
      }
      onError('')
      setNote('用户规则已保存。')
    } finally {
      setIsSavingUser(false)
    }
  }

  const clearUser = async () => {
    const id = userId.trim()
    if (!id) {
      onError('先填写用户 ID。')
      return
    }
    setNote('')
    setIsSavingUser(true)
    try {
      const result = await deleteUserDownload(token, id)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 204) {
        onError(failureText(result.status))
        return
      }
      onError('')
      setUserAllowed(true)
      setNote('已清除该用户的覆盖，下载恢复为允许。')
    } finally {
      setIsSavingUser(false)
    }
  }

  return (
    <VStack gap={4}>
      <VStack gap={1}>
        <Heading level={2}>传输管控</Heading>
        <Text type="supporting" color="secondary">
          水印、下载开关和每人下载次数。规则在服务端执行。
        </Text>
      </VStack>
      {note ? <Banner status="success" title={note} container="section" /> : null}
      {policy ? (
        <VStack gap={3}>
          <Switch
            label="下载时加水印"
            description="允许下载时，图片会叠上用户名和日期。网盘里的原文件不变。"
            value={policy.watermark_enabled}
            isLoading={isSavingPolicy}
            onChange={(checked) =>
              void changePolicy({...policy, watermark_enabled: checked})
            }
          />
          <Switch
            label="允许下载"
            description="关闭后，这个组织里的文件下载都会被拒绝。"
            value={policy.downloads_enabled}
            isLoading={isSavingPolicy}
            onChange={(checked) =>
              void changePolicy({...policy, downloads_enabled: checked})
            }
          />
        </VStack>
      ) : (
        <Text type="body">正在读取组织策略。</Text>
      )}
      <VStack gap={3}>
        <Heading level={3}>文件规则</Heading>
        {fileId ? (
          <Text type="body">
            {fileName ?? '已选文件'}，已记录 {downloadsUsed} 次下载。
          </Text>
        ) : (
          <Text type="body">在列表里点一个文件，再设置它的下载规则。</Text>
        )}
        <Switch
          label="允许下载这个文件"
          value={downloadAllowed}
          isDisabled={!fileId}
          onChange={(checked) => setDownloadAllowed(checked)}
        />
        <Switch
          label="限制每人的下载次数"
          description="关闭后不限制次数。修改上限不会清掉已有计数。"
          value={maxDownloads !== null}
          isDisabled={!fileId}
          onChange={(checked) => setMaxDownloads(checked ? (maxDownloads ?? 1) : null)}
        />
        {maxDownloads !== null ? (
          <NumberInput
            label="每人最多下载次数"
            description="0 表示下一次下载就会被拒绝。"
            value={maxDownloads}
            min={0}
            isIntegerOnly
            onChange={setMaxDownloads}
          />
        ) : null}
        <Button label="保存文件规则" isLoading={isSavingFile} onClick={() => void saveFile()} />
      </VStack>
      <VStack gap={3}>
        <Heading level={3}>用户规则</Heading>
        <TextInput
          label="用户 ID"
          description="保存会写入这个用户的下载开关。清除覆盖后，该用户恢复为允许下载。"
          value={userId}
          onChange={setUserId}
        />
        <Switch
          label="允许该用户下载"
          value={userAllowed}
          onChange={(checked) => setUserAllowed(checked)}
        />
        <HStack gap={3}>
          <Button label="保存用户规则" isLoading={isSavingUser} onClick={() => void saveUser()} />
          <Button label="清除用户覆盖" isLoading={isSavingUser} onClick={() => void clearUser()} />
        </HStack>
      </VStack>
    </VStack>
  )
}
