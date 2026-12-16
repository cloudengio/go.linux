# Package [cloudeng.io/linux/keyrings](https://pkg.go.dev/cloudeng.io/linux/keyrings?tab=doc)

```go
import cloudeng.io/linux/keyrings
```

Package keyrings provides a file based API for working with the linux kernel
keyrings facility. It is primarily intended for injecting and accssing
secrets inside a linux docker container without having to use docker swarm
or other container orchestration tools. A typical use case would be to
pipe in cloud service credentials to a container when it is started and
for those credentials to be used to access other services, such as a cloud
secrets manager etc. It is not intended for user centric, interactive use,
as per the gnome or macos keychain/keyring facilities.

## Types
### Type Option
```go
type Option func(o *options)
```
Option represents an option for configuring a keyrings.T

### Functions

```go
func WithKeyPermissions(perm keyctl.KeyPerm) Option
```
WithKeyPermissions sets the permissions applied to each key written.
The default is to leave the permissions that the kernel applies when a key
is created, which are all permissions for a caller that possesses the key
and view for its owner.

Granting the owner more, with keyctl.PermUserAll, is what allows a caller
that does not possess a key to use it, possession being a property of a
thread's keyring subscription rather than of the uid it runs as. It is
worth doing only for a keyring that is reached by its identifier rather
than through the subscription a process inherited, since it also means that
any process running as the same user may read the key once it can reach the
keyring; note that the permissions cannot be set at all by a caller that
does not already possess the key.


```go
func WithKeyring(keyring keyctl.Keyring) Option
```
WithKeyring specifies the keyring to use for storing and retrieving secrets.

Prefer a keyring with an identifier of its own, such as one from
keyctl.CreateKeyring or keyctl.OpenKeyring, over the special keyrings that
keyctl.SessionKeyring and its siblings return: see T for why that matters to
a program with more than one goroutine.




### Type Store
```go
type Store struct {
	// contains filtered or unexported fields
}
```
Store is an objstore.Store and objstore.Lister backed by Linux kernel
keyrings. Each object is one "user" key in the keyring, described as
"<prefix>/<key>" or as "<key>" if prefix is empty.

A keyring has no conditional write, so the atomicity that objstore.Store
requires comes from an objstore.Locker held for the whole of each operation:
by default the advisory file locks of objstore.NewFileLocker, which make the
guarantees hold across every process that uses the same lock directory (see
WithStoreLockDir and WithStoreLocker). They do not extend to a process that
writes the same keyring without taking the lock, including keyctl(1).

Versions are derived from an object's contents, see objstore.ContentVersion.

The keyring must be one that every goroutine agrees on, which rules out
the special keyrings for a program that joins a new session keyring: see T.
Nothing here can detect the disagreement, because the kernel reports a
search of the wrong keyring exactly as it reports a key that is not there,
so the Store would report ErrNotExist for a key it had just written.

Keyrings are small: the kernel bounds both the number of keys a user may
hold and the bytes of payload across them (/proc/sys/kernel/keys/maxkeys
and maxbytes, 200 and 20000 by default for a non-root user), and a quota
exceeded whilst writing is reported by Put as EDQUOT. This Store is for the
handful of secrets a container is started with, not for bulk storage.

### Functions

```go
func NewStore(kr *T, prefix string, opts ...StoreOption) (*Store, error)
```
NewStore returns a Store backed by kr. If prefix is non-empty, keys are
stored with "<prefix>/" prepended to the key description, which is how two
Stores over one keyring keep separate namespaces. An error is returned if
the lock directory cannot be created.



### Methods

```go
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) error
```
Delete implements objstore.Store.


```go
func (s *Store) Get(ctx context.Context, key string) ([]byte, objstore.Version, error)
```
Get implements objstore.Store.


```go
func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[string, error]
```
List implements objstore.Lister. Only the keys of this Store's own keyring
are listed, and only those that it could have written: a "user" key whose
description starts with the Store's prefix. A key that the caller may not
view is skipped rather than reported, since it cannot be read either.


```go
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (objstore.Version, error)
```
Put implements objstore.Store. PutOptions.Perm is ignored: access to a key
is governed by the keyring's own permissions, see keyctl_setperm(3).


```go
func (s *Store) Scope() objstore.Scope
```
Scope implements objstore.Store.


```go
func (s *Store) Take(ctx context.Context, key string) ([]byte, error)
```
Take implements objstore.Store.




### Type StoreOption
```go
type StoreOption func(*storeOptions)
```
StoreOption configures a Store.

### Functions

```go
func WithStoreLockDir(dir string) StoreOption
```
WithStoreLockDir sets the directory used for the advisory lock files
that make a Store's read-modify-write sequences atomic across processes,
see objstore.NewFileLocker. The default is a directory under os.TempDir.

The directory must be visible to every process sharing the keyring,
which for the intended use of this package — a keyring passed into a
container — means that the processes inside the container that share the
keyring must also share the mount this directory is on. An empty string
selects objstore.NewKeyedLocker instead, and so a Store whose Scope is
objstore.ScopeProcess rather than objstore.ScopeHost: two processes will
then interleave a read-modify-write and lose writes. That Locker uses the
process-wide lock, so every Store in this process that selects it excludes
the others, whichever keyring they are over.


```go
func WithStoreLocker(l objstore.Locker, scope objstore.Scope) StoreOption
```
WithStoreLocker sets the Locker used to serialize operations on a key,
and the Scope that the Store reports as a result; it is the caller's
responsibility that the two agree. It is intended for a lock whose scope
differs from that of the lock files, such as the objstore.NewLeaseLocker
over a shared Store that objstore.ScopeGlobal requires. A nil Locker leaves
the default, or whatever WithStoreLockDir selected, in place.




### Type T
```go
type T struct {
	// contains filtered or unexported fields
}
```
T provides access to linux kernel keyrings.

A T over one of the special keyrings — what keyctl.SessionKeyring,
keyctl.UserKeyring, keyctl.ProcessKeyring and keyctl.ThreadKeyring return,
and so what New uses by default — names its keyring by a negative constant
that the kernel resolves against the *calling thread* on every call,
rather than by the keyring's own identifier. Two goroutines therefore
agree on which keyring that is only for as long as their OS threads do,
and a program that calls KEYCTL_JOIN_SESSION_KEYRING, which replaces the
session keyring of the one thread that calls it, breaks that agreement for
every thread cloned before the call: a secret written by one goroutine is
then simply absent for another, reported as fs.ErrNotExist rather than as an
error, since a search that finds nothing and a search of the wrong keyring
are indistinguishable.

Pass WithKeyring a keyring with an identifier of its own to avoid this
entirely; keyctl.CreateKeyring and keyctl.OpenKeyring return one.

### Functions

```go
func New(opts ...Option) (*T, error)
```
New creates a new keyrings.T. If WithKeyring is not specified then the
session keyring is used, which is the keyring that secrets piped into a
container are injected into, and which carries the caveat described for T.



### Methods

```go
func (s *T) Delete(_ context.Context, name string) error
```
Delete removes a secret from the kernel keyring.


```go
func (s *T) ReadFile(name string) ([]byte, error)
```


```go
func (s *T) ReadFileCtx(_ context.Context, name string) ([]byte, error)
```
ReadFileCtx reads a secret from the kernel keyring.


```go
func (s *T) WriteFile(name string, data []byte, mode fs.FileMode) error
```


```go
func (s *T) WriteFileCtx(_ context.Context, name string, data []byte, _ fs.FileMode) error
```
WriteFileCtx writes a secret to the kernel keyring. The fs.FileMode
parameter is ignored: a key's access is governed by its own permissions,
see WithKeyPermissions.







