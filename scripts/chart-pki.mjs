import { strict as assert } from 'node:assert'
import { readFileSync } from 'node:fs'
import { parse, parseAllDocuments } from 'yaml'

function resources(name) {
  return parseAllDocuments(readFileSync('dist/charts/' + name + '.yaml', 'utf8')).map((doc) => {
    assert.deepEqual(doc.errors, [])
    return doc.toJS()
  })
}

const issuers = {
  'aws-private-ca': ['AWSPCAIssuer', 'awspca.cert-manager.io'],
  'google-cas': ['GoogleCASIssuer', 'cas-issuer.jetstack.io'],
  'cert-manager': ['Issuer', 'cert-manager.io'],
}

for (const workload of ['hub', 'controller']) {
  const hub = workload === 'hub'
  for (const provider of ['', ...Object.keys(issuers), 'external-secret', 'azure-key-vault']) {
    const docs = resources([workload, provider].filter(Boolean).join('-'))
    const get = (kind) => docs.find((obj) => obj.kind === kind)
    const pod = get(hub ? 'StatefulSet' : 'Deployment').spec.template.spec
    const config = parse(get('ConfigMap').data['gantry.yaml']).controllerTLS
    assert.equal(config.trustDomain, 'fleet.example.org')
    if (hub)
      assert.ok(
        docs.some(
          (obj) =>
            obj.kind === 'Service' &&
            obj.metadata.name === 'gantry-control' &&
            obj.spec.ports.some((p) => p.port === 8443 && p.targetPort === 'tls-control'),
        ),
      )
    for (const init of pod.initContainers ?? []) {
      assert.ok(!init.volumeMounts.some((m) => ['controller-tls', 'kube-api'].includes(m.name)))
    }
    const rules = docs
      .filter((obj) => obj.kind === 'Role')
      .flatMap((obj) => obj.rules)
      .filter((rule) => rule.resources.includes('secrets'))
    const tls = pod.volumes.find((v) => v.name === 'controller-tls')
    const mount = pod.containers[0].volumeMounts.find((v) => v.name === 'controller-tls')
    if (!provider) {
      assert.equal(config.mode, 'managed')
      assert.equal(tls, undefined)
      assert.equal(mount, undefined)
      assert.equal(get('Certificate'), undefined)
      if (hub) {
        assert.equal(config.serverName, 'controllers.example.org')
        assert.equal(rules.length, 0)
      } else {
        assert.equal(config.secretNamespace, 'gantry-system')
        assert.equal(config.secretName, 'gantry-dev-0-identity')
        assert.deepEqual(rules, [
          {
            apiGroups: [''],
            resources: ['secrets'],
            resourceNames: [config.secretName],
            verbs: ['get', 'update'],
          },
        ])
      }
      continue
    }
    assert.equal(rules.length, 0)
    assert.equal(config.mode, 'external')
    assert.equal(mount.readOnly, true)
    assert.equal(config.caFile, mount.mountPath + '/ca.crt')
    assert.equal(config.certFile, mount.mountPath + '/tls.crt')
    assert.equal(config.keyFile, mount.mountPath + '/tls.key')
    if (provider === 'azure-key-vault') {
      assert.equal(pod.containers.length, 1)
      assert.equal(pod.securityContext.runAsUser, 65532)
      assert.equal(tls.csi.driver, 'secrets-store.csi.k8s.io')
      assert.equal(tls.csi.readOnly, true)
      assert.equal(tls.csi.volumeAttributes.secretProviderClass, workload + '-vault')
      assert.equal(get('Certificate'), undefined)
      continue
    }
    const [pair, trust] = tls.projected.sources.map((s) => s.secret)
    assert.equal(pair.name, workload + '-issued')
    assert.deepEqual(
      pair.items.map((v) => [v.key, v.path]),
      [
        ['tls.crt', 'tls.crt'],
        ['tls.key', 'tls.key'],
      ],
    )
    assert.deepEqual(trust.items, [{ key: 'ca.crt', path: 'ca.crt' }])
    if (provider === 'external-secret') {
      assert.equal(trust.name, pair.name)
      assert.equal(get('Certificate'), undefined)
      continue
    }
    assert.equal(trust.name, 'gantry-peer-trust')
    assert.equal(get('Certificate').apiVersion, 'cert-manager.io/v1')
    const cert = get('Certificate').spec
    assert.equal(cert.secretName, pair.name)
    assert.deepEqual([cert.issuerRef.kind, cert.issuerRef.group], issuers[provider])
    assert.deepEqual(cert.usages, ['digital signature', hub ? 'server auth' : 'client auth'])
    assert.equal(cert.privateKey.rotationPolicy, 'Always')
    assert.deepEqual(cert.dnsNames, hub ? ['controllers.example.org'] : undefined)
    assert.deepEqual(cert.uris, hub ? undefined : ['spiffe://fleet.example.org/gantry/controller/dev-0'])
  }
}
const ip = resources('hub-ip').find((obj) => obj.kind === 'Certificate').spec
assert.deepEqual(ip.ipAddresses, ['127.0.0.1'])
assert.equal(ip.dnsNames, undefined)
const spc = parse(readFileSync('deploy/examples/azure-key-vault-class.yaml', 'utf8'))
const azure = parse(readFileSync('deploy/examples/azure-key-vault.yaml', 'utf8'))
assert.equal(spc.metadata.name, azure.controllerPKI.secretProviderClass)
assert.equal(spc.spec.provider, 'azure')
assert.equal(spc.spec.parameters.clientID, '<managed-identity-client-id>')
assert.equal(spc.spec.parameters.useVMManagedIdentity, undefined)
const files = parse(spc.spec.parameters.objects).array.map((obj) => parse(obj))
assert.deepEqual(
  files.map((obj) => obj.objectAlias),
  ['tls.crt', 'tls.key', 'ca.crt'],
)
for (const file of files) {
  assert.equal(file.objectType, 'secret')
  // The stock CSI driver can leave the projected files owned by root:root.
  assert.equal(file.filePermission, '0444')
}
console.log('Managed identities, Secret permissions, AWS, Google, Azure and external PKI manifests passed')
